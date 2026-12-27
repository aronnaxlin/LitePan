package builtin

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/scrypt"

	"litepan/internal/store"
)

const (
	gwQueueKVKey       = "gw_queue"
	gwJobKVPrefix      = "gw_job:"
	portalUserKVPrefix = "portal_user:"

	gwMaxArgs         = 64
	gwMaxBody         = 576 * 1024
	gwMaxStdin        = 512 * 1024
	gwMaxArgLen       = 1024
	gwMaxURLLen       = 4096
	gwSyncTimeout     = 600 * time.Second
	gwAsyncTimeout    = 3600 * time.Second
	gwMaxJobs         = 100
	gwMaxRunningJobs  = 8
	gwMaxOutputBytes  = 4 << 20
	gwMaxPending      = 50
	gwPerWhoPerDay    = 10
	gwMaxText         = 500
	gwMaxWho          = 64
	portalMaxFormBody = 4096
	portalSessionTTL  = 7 * 24 * time.Hour
	portalFailLimit   = 5
	portalFailWindow  = 10 * time.Minute
)

var (
	gwDenyCommands = map[string]bool{
		"login":   true,
		"logout":  true,
		"config":  true,
		"skill":   true,
		"upload":  true,
		"serve":   true,
		"gateway": true,
		"portal":  true,
	}
	gwDenyPairs = map[string]bool{
		"share login":  true,
		"share logout": true,
		"tmdb login":   true,
	}
	gwAllowStdinPairs = map[string]bool{
		"share ls":       true,
		"share save":     true,
		"organize apply": true,
	}
	gwDenyFlags = map[string]bool{
		"--host":           true,
		"--data-dir":       true,
		"-data-dir":        true,
		"--listen":         true,
		"-listen":          true,
		"--strm-dir":       true,
		"-strm-dir":        true,
		"--gateway-listen": true,
		"-gateway-listen":  true,
	}
	gwURLPrefixes = []string{"magnet:?", "https://", "http://", "ed2k://"}
	reStripCtrl   = regexp.MustCompile(`[\x00-\x08\x0b-\x1f\x7f]`)
)

// GatewayConfig configures the built-in Cloudflare-ready HTTP gateway and friend request portal.
type GatewayConfig struct {
	AdminToken          string
	QueueToken          string
	PortalSessionSecret string
	PortalPrefix        string
	DataDir             string
	Executable          string
	SyncTimeout         time.Duration
	AsyncTimeout        time.Duration
	Log                 *slog.Logger
	ExecRunner          func(ctx context.Context, args []string) (stdout, stderr string, exitCode int, err error)
	ExecRunnerWithStdin func(ctx context.Context, args []string, stdin string) (stdout, stderr string, exitCode int, err error)
}

type GatewayQueueItem struct {
	ID       string `json:"id"`
	Who      string `json:"who"`
	Text     string `json:"text"`
	Created  string `json:"created"`
	Status   string `json:"status"`
	Note     string `json:"note"`
	Resolved string `json:"resolved,omitempty"`
}

type GatewayJob struct {
	ID       string   `json:"id"`
	Status   string   `json:"status"`
	Args     []string `json:"args"`
	Started  string   `json:"started"`
	Finished string   `json:"finished,omitempty"`
	Stdout   string   `json:"stdout,omitempty"`
	Stderr   string   `json:"stderr,omitempty"`
	ExitCode *int     `json:"exit_code,omitempty"`
	Error    string   `json:"error,omitempty"`
}

type Gateway struct {
	state *store.CLIState
	cfg   GatewayConfig
	log   *slog.Logger

	mu    sync.Mutex
	jobs  map[string]*GatewayJob
	fails map[string][]time.Time
}

// NewGateway initializes the built-in gateway & friend portal backed by LitePan's cli_kv table.
func NewGateway(ctx context.Context, state *store.CLIState, cfg GatewayConfig) (*Gateway, error) {
	if state == nil {
		return nil, errors.New("gateway requires CLIState store")
	}
	if strings.TrimSpace(cfg.AdminToken) == "" {
		return nil, errors.New("gateway requires LITEPAN_GATEWAY_TOKEN (or GATEWAY_TOKEN)")
	}
	if cfg.PortalPrefix == "" {
		cfg.PortalPrefix = "/portal"
	}
	cfg.PortalPrefix = "/" + strings.Trim(strings.TrimSpace(cfg.PortalPrefix), "/")
	if cfg.SyncTimeout <= 0 {
		cfg.SyncTimeout = gwSyncTimeout
	}
	if cfg.AsyncTimeout <= 0 {
		cfg.AsyncTimeout = gwAsyncTimeout
	}
	if cfg.Executable == "" {
		if exe, err := os.Executable(); err == nil {
			cfg.Executable = exe
		}
	}
	log := cfg.Log
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	g := &Gateway{
		state: state,
		cfg:   cfg,
		log:   log,
		jobs:  map[string]*GatewayJob{},
		fails: map[string][]time.Time{},
	}
	g.loadJobsOnStart(ctx)
	return g, nil
}

func gwNow() string {
	return time.Now().Format("2006-01-02T15:04:05-0700")
}

func randomHexID(bytesLen int) string {
	b := make([]byte, bytesLen)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (g *Gateway) loadJobsOnStart(ctx context.Context) {
	entries, err := g.state.ListKVPrefix(ctx, gwJobKVPrefix)
	if err != nil {
		return
	}
	for _, e := range entries {
		var j GatewayJob
		if json.Unmarshal([]byte(e.Value), &j) != nil || j.ID == "" {
			continue
		}
		if j.Status == "running" {
			j.Status = "lost"
			j.Error = "gateway restarted while the job was running; check journal/logs before resubmitting"
			b, _ := json.Marshal(j)
			_ = g.state.SetKV(ctx, gwJobKVPrefix+j.ID, string(b))
		}
		cp := j
		g.jobs[j.ID] = &cp
	}
}

// ---------- Argument validation (strict parity + subcommand hardening) ----------

func isDisallowedGatewayRune(r rune) bool {
	// Allow standard whitespace (\n, \r, \t) so multi-line 115 share texts work safely via execve (no shell).
	if r == '\n' || r == '\r' || r == '\t' {
		return false
	}
	// Equivalent to Python unicodedata.category(r) in {"Cc", "Cf", "Cs", "Co", "Cn"}.
	return !unicode.In(r, unicode.L, unicode.M, unicode.N, unicode.P, unicode.S, unicode.Z)
}

func gatewayArgProblem(a string, longAllowed bool) string {
	if strings.TrimSpace(a) == "" {
		return "empty"
	}
	limit := gwMaxArgLen
	if longAllowed {
		limit = gwMaxURLLen
	} else {
		for _, p := range gwURLPrefixes {
			if strings.HasPrefix(a, p) {
				limit = gwMaxURLLen
				break
			}
		}
	}
	if utf8.RuneCountInString(a) > limit {
		return fmt.Sprintf("too long (%d > %d chars)", utf8.RuneCountInString(a), limit)
	}
	pos := 0
	for _, r := range a {
		if isDisallowedGatewayRune(r) {
			return fmt.Sprintf("disallowed char U+%04X at position %d", r, pos)
		}
		pos++
	}
	return ""
}

func extractGatewayPositionals(args []string) ([]string, string) {
	var positionals []string
	skipNext := false
	afterDash := false
	for _, a := range args {
		if afterDash {
			positionals = append(positionals, a)
			continue
		}
		if a == "--" {
			afterDash = true
			continue
		}
		if skipNext {
			skipNext = false
			continue
		}
		k, _, hasEq := strings.Cut(a, "=")
		if gwDenyFlags[k] {
			return nil, k
		}
		if isFlagToken(a) {
			if !hasEq && allValuedFlags[a] {
				skipNext = true
			}
			continue
		}
		positionals = append(positionals, a)
	}
	return positionals, ""
}

// validateGatewayArgs validates /run args and returns (httpStatus, error).
func validateGatewayArgs(args []string) (int, error) {
	if len(args) == 0 || len(args) > gwMaxArgs {
		return http.StatusBadRequest, fmt.Errorf("invalid request: bad args count (1..%d)", gwMaxArgs)
	}
	positionals, deniedFlag := extractGatewayPositionals(args)
	if deniedFlag != "" {
		return http.StatusForbidden, fmt.Errorf("forbidden: %s", deniedFlag)
	}
	isShare := len(positionals) >= 2 && positionals[0] == "share" && (positionals[1] == "ls" || positionals[1] == "save")
	for i, a := range args {
		if prob := gatewayArgProblem(a, isShare); prob != "" {
			shown := a
			if len([]rune(shown)) > 40 {
				shown = string([]rune(shown)[:40]) + "…"
			}
			return http.StatusBadRequest, fmt.Errorf("invalid request: bad arg #%d %q: %s", i, shown, prob)
		}
	}

	if len(positionals) > 0 {
		cmd := positionals[0]
		if gwDenyCommands[cmd] {
			return http.StatusForbidden, fmt.Errorf("forbidden: %s", cmd)
		}
		if len(positionals) > 1 {
			pair := cmd + " " + positionals[1]
			if gwDenyPairs[pair] {
				return http.StatusForbidden, fmt.Errorf("forbidden: %s", pair)
			}
		}
	}
	return 0, nil
}

func validateGatewayStdin(args []string, stdin string) (int, error) {
	if stdin == "" {
		return 0, nil
	}
	if len(stdin) > gwMaxStdin {
		return http.StatusBadRequest, fmt.Errorf("invalid request: stdin too large (max %d bytes)", gwMaxStdin)
	}
	if strings.ContainsRune(stdin, 0) {
		return http.StatusBadRequest, errors.New("invalid request: stdin contains NUL byte")
	}
	positionals, _ := extractGatewayPositionals(args)
	pair := ""
	hasDash := false
	if len(positionals) >= 2 {
		pair = positionals[0] + " " + positionals[1]
		for _, p := range positionals[2:] {
			if p == "-" {
				hasDash = true
				break
			}
		}
	}
	if !gwAllowStdinPairs[pair] || !hasDash {
		return http.StatusForbidden, errors.New("forbidden: stdin is only allowed for share ls -, share save -, and organize apply -")
	}
	return 0, nil
}

// ---------- Subprocess runner with sanitized env ----------

type limitedBuffer struct {
	buf       bytes.Buffer
	max       int
	truncated bool
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.buf.Len() < l.max {
		rem := l.max - l.buf.Len()
		if len(p) <= rem {
			_, _ = l.buf.Write(p)
		} else {
			_, _ = l.buf.Write(p[:rem])
			l.truncated = true
		}
	} else {
		l.truncated = true
	}
	return len(p), nil
}

func (l *limitedBuffer) String() string {
	s := l.buf.String()
	if l.truncated {
		s += "\n... (output truncated)"
	}
	return s
}

func (g *Gateway) runCLI(ctx context.Context, args []string, stdin string) (string, string, int, error) {
	if g.cfg.ExecRunnerWithStdin != nil {
		return g.cfg.ExecRunnerWithStdin(ctx, args, stdin)
	}
	if g.cfg.ExecRunner != nil {
		return g.cfg.ExecRunner(ctx, args)
	}
	if strings.TrimSpace(g.cfg.Executable) == "" {
		return "", "", -1, errors.New("litepan executable path unavailable")
	}
	cmd := exec.CommandContext(ctx, g.cfg.Executable, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	// Explicitly construct a clean environment so gateway/portal/server secrets never leak to CLI children.
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + firstNonEmpty(os.Getenv("HOME"), "/tmp"),
		"TMPDIR=" + firstNonEmpty(os.Getenv("TMPDIR"), "/tmp"),
	}
	if g.cfg.DataDir != "" {
		env = append(env, "LITEPAN_DATA_DIR="+g.cfg.DataDir)
		cfgDir := firstNonEmpty(strings.TrimSpace(os.Getenv("LITEPAN_CONFIG_DIR")), g.cfg.DataDir+"/.cli-config")
		env = append(env, "LITEPAN_CONFIG_DIR="+cfgDir)
	}
	if acc := strings.TrimSpace(os.Getenv("LITEPAN_ACCOUNT_ID")); acc != "" {
		env = append(env, "LITEPAN_ACCOUNT_ID="+acc)
	}
	cmd.Env = env
	var stdout, stderr limitedBuffer
	stdout.max = gwMaxOutputBytes
	stderr.max = gwMaxOutputBytes
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err == nil {
		return stdout.String(), stderr.String(), 0, nil
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return stdout.String(), stderr.String(), -1, context.DeadlineExceeded
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return stdout.String(), stderr.String(), exitErr.ExitCode(), nil
	}
	return stdout.String(), stderr.String(), -1, err
}

// ---------- Queue & Job Persistence in cli_kv ----------

func loadQueueItems(ctx context.Context, state *store.CLIState) ([]GatewayQueueItem, error) {
	if state == nil {
		return nil, errors.New("CLI 状态存储未就绪")
	}
	raw, ok, err := state.GetKV(ctx, gwQueueKVKey)
	if err != nil {
		return nil, err
	}
	if !ok || strings.TrimSpace(raw) == "" {
		return []GatewayQueueItem{}, nil
	}
	var items []GatewayQueueItem
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return []GatewayQueueItem{}, nil
	}
	return items, nil
}

func saveQueueItems(ctx context.Context, state *store.CLIState, items []GatewayQueueItem) error {
	b, _ := json.Marshal(items)
	return state.SetKV(ctx, gwQueueKVKey, string(b))
}

var (
	errQueueFull  = errors.New("queue full")
	errDailyLimit = errors.New("daily limit reached")
)

func (g *Gateway) submitQueueItem(ctx context.Context, who, text string) (*GatewayQueueItem, error) {
	who = strings.TrimSpace(reStripCtrl.ReplaceAllString(who, ""))
	text = strings.TrimSpace(reStripCtrl.ReplaceAllString(text, ""))
	if who == "" || utf8.RuneCountInString(who) > gwMaxWho || text == "" || utf8.RuneCountInString(text) > gwMaxText {
		return nil, errors.New("who/text missing or too long")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	items, err := loadQueueItems(ctx, g.state)
	if err != nil {
		return nil, err
	}
	day := time.Now().Format("2006-01-02")
	pendingCount := 0
	whoToday := 0
	for _, it := range items {
		if it.Status == "pending" {
			pendingCount++
		}
		if it.Who == who && strings.HasPrefix(it.Created, day) {
			whoToday++
		}
	}
	if pendingCount >= gwMaxPending {
		return nil, errQueueFull
	}
	if whoToday >= gwPerWhoPerDay {
		return nil, errDailyLimit
	}
	item := GatewayQueueItem{
		ID:      randomHexID(4),
		Who:     who,
		Text:    text,
		Created: gwNow(),
		Status:  "pending",
		Note:    "",
	}
	items = append(items, item)
	if err := saveQueueItems(ctx, g.state, items); err != nil {
		return nil, err
	}
	g.log.Info("gateway queue submit", "id", item.ID, "who", item.Who)
	return &item, nil
}

func resolveQueueItem(ctx context.Context, state *store.CLIState, id, status, note string) (*GatewayQueueItem, error) {
	if status != "done" && status != "rejected" && status != "pending" {
		return nil, errors.New("status must be done|rejected|pending")
	}
	note = reStripCtrl.ReplaceAllString(note, "")
	if runes := []rune(note); len(runes) > gwMaxText {
		note = string(runes[:gwMaxText])
	}
	items, err := loadQueueItems(ctx, state)
	if err != nil {
		return nil, err
	}
	for i := range items {
		if items[i].ID == id {
			items[i].Status = status
			items[i].Note = note
			items[i].Resolved = gwNow()
			if err := saveQueueItems(ctx, state, items); err != nil {
				return nil, err
			}
			cp := items[i]
			return &cp, nil
		}
	}
	return nil, os.ErrNotExist
}

// ---------- Portal Password & Session Helpers (100% compatible with portal.py & useradd.py) ----------

func hashPortalPassword(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	dk, err := scrypt.Key([]byte(password), salt, 16384, 8, 1, 32)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("scrypt$%s$%s", hex.EncodeToString(salt), hex.EncodeToString(dk)), nil
}

func verifyPortalPasswordRecord(record, password string) bool {
	dummySalt := make([]byte, 16)
	dummyHash := make([]byte, 32)
	validRec := false
	salt, want := dummySalt, dummyHash
	parts := strings.Split(record, "$")
	if len(parts) == 3 && parts[0] == "scrypt" {
		if s, err1 := hex.DecodeString(parts[1]); err1 == nil && len(s) > 0 {
			if w, err2 := hex.DecodeString(parts[2]); err2 == nil && len(w) == 32 {
				salt, want, validRec = s, w, true
			}
		}
	}
	// Always perform scrypt work to prevent timing user enumeration.
	got, err := scrypt.Key([]byte(password), salt, 16384, 8, 1, 32)
	if err != nil {
		return false
	}
	return validRec && subtle.ConstantTimeCompare(got, want) == 1
}

func (g *Gateway) portalSign(s string) string {
	mac := hmac.New(sha256.New, []byte(g.cfg.PortalSessionSecret))
	_, _ = mac.Write([]byte(s))
	return hex.EncodeToString(mac.Sum(nil))
}

func (g *Gateway) makePortalSession(user string) string {
	exp := time.Now().Add(portalSessionTTL).Unix()
	payload := base64.URLEncoding.EncodeToString([]byte(fmt.Sprintf("%s|%d", user, exp)))
	return payload + "." + g.portalSign(payload)
}

func (g *Gateway) readPortalSession(raw string) string {
	idx := strings.LastIndexByte(raw, '.')
	if idx <= 0 {
		return ""
	}
	payload, sig := raw[:idx], raw[idx+1:]
	if !hmac.Equal([]byte(sig), []byte(g.portalSign(payload))) {
		return ""
	}
	decoded, err := base64.URLEncoding.DecodeString(payload)
	if err != nil {
		return ""
	}
	s := string(decoded)
	sep := strings.LastIndexByte(s, '|')
	if sep <= 0 {
		return ""
	}
	user := s[:sep]
	exp, err := strconv.ParseInt(s[sep+1:], 10, 64)
	if err != nil || exp <= time.Now().Unix() {
		return ""
	}
	return user
}

func (g *Gateway) portalCSRF(sess string) string {
	sig := g.portalSign("csrf|" + sess)
	if len(sig) > 32 {
		return sig[:32]
	}
	return sig
}

// ---------- HTTP Handler ----------

func (g *Gateway) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g.isPortalPath(r.URL.Path) {
			g.handlePortal(w, r)
			return
		}
		g.handleGateway(w, r)
	})
}

func (g *Gateway) isPortalPath(p string) bool {
	if g.cfg.PortalSessionSecret == "" {
		return false
	}
	return p == g.cfg.PortalPrefix || strings.HasPrefix(p, g.cfg.PortalPrefix+"/")
}

func (g *Gateway) authRole(r *http.Request) string {
	got := r.Header.Get("Authorization")
	if got == "" {
		return ""
	}
	if g.cfg.AdminToken != "" && subtle.ConstantTimeCompare([]byte(got), []byte("Bearer "+g.cfg.AdminToken)) == 1 {
		return "admin"
	}
	if g.cfg.QueueToken != "" && subtle.ConstantTimeCompare([]byte(got), []byte("Bearer "+g.cfg.QueueToken)) == 1 {
		return "submit"
	}
	return ""
}

func writeGatewayJSON(w http.ResponseWriter, status int, obj any) {
	b, _ := json.Marshal(obj)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

func decodeGatewayBody(w http.ResponseWriter, r *http.Request) (map[string]any, error) {
	r.Body = http.MaxBytesReader(w, r.Body, gwMaxBody)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, errors.New("bad body size")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, errors.New("bad body size")
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return nil, errors.New("body must be an object")
	}
	return out, nil
}

func (g *Gateway) handleGateway(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	switch r.Method {
	case http.MethodGet:
		if p == "/health" {
			writeGatewayJSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		}
		if p == "/queue" {
			if g.authRole(r) != "admin" {
				writeGatewayJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
				return
			}
			st := r.URL.Query().Get("status")
			g.mu.Lock()
			items, err := loadQueueItems(r.Context(), g.state)
			g.mu.Unlock()
			if err != nil {
				writeGatewayJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
				return
			}
			filtered := make([]GatewayQueueItem, 0, len(items))
			for _, it := range items {
				if st == "" || it.Status == st {
					filtered = append(filtered, it)
				}
			}
			writeGatewayJSON(w, http.StatusOK, map[string]any{"items": filtered})
			return
		}
		if strings.HasPrefix(p, "/job/") {
			if g.authRole(r) != "admin" {
				writeGatewayJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
				return
			}
			jid := strings.TrimPrefix(p, "/job/")
			g.mu.Lock()
			j, ok := g.jobs[jid]
			var cp GatewayJob
			if ok && j != nil {
				cp = *j
			}
			g.mu.Unlock()
			if !ok {
				writeGatewayJSON(w, http.StatusNotFound, map[string]any{"error": "no such job"})
				return
			}
			writeGatewayJSON(w, http.StatusOK, cp)
			return
		}
		writeGatewayJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})

	case http.MethodPost:
		role := g.authRole(r)
		if p == "/queue" {
			if role == "" {
				writeGatewayJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
				return
			}
			d, err := decodeGatewayBody(w, r)
			if err != nil {
				writeGatewayJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request: " + err.Error()})
				return
			}
			item, err := g.submitQueueItem(r.Context(), asStr(d["who"]), asStr(d["text"]))
			if err != nil {
				if errors.Is(err, errQueueFull) || errors.Is(err, errDailyLimit) {
					writeGatewayJSON(w, http.StatusTooManyRequests, map[string]any{"error": err.Error()})
					return
				}
				writeGatewayJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request: " + err.Error()})
				return
			}
			writeGatewayJSON(w, http.StatusCreated, map[string]any{"id": item.ID})
			return
		}
		if strings.HasPrefix(p, "/queue/") {
			if role != "admin" {
				writeGatewayJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
				return
			}
			qid := strings.TrimPrefix(p, "/queue/")
			d, err := decodeGatewayBody(w, r)
			if err != nil {
				writeGatewayJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request: " + err.Error()})
				return
			}
			g.mu.Lock()
			item, err := resolveQueueItem(r.Context(), g.state, qid, asStr(d["status"]), asStr(d["note"]))
			g.mu.Unlock()
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					writeGatewayJSON(w, http.StatusNotFound, map[string]any{"error": "no such item"})
					return
				}
				writeGatewayJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request: " + err.Error()})
				return
			}
			writeGatewayJSON(w, http.StatusOK, item)
			return
		}
		if p == "/run" {
			if role != "admin" {
				writeGatewayJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
				return
			}
			g.handleRun(w, r)
			return
		}
		writeGatewayJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})

	default:
		writeGatewayJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
	}
}

func (g *Gateway) handleRun(w http.ResponseWriter, r *http.Request) {
	d, err := decodeGatewayBody(w, r)
	if err != nil {
		writeGatewayJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request: " + err.Error()})
		return
	}
	rawArgs, ok := d["args"].([]any)
	if !ok {
		writeGatewayJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request: args must be a list"})
		return
	}
	args := make([]string, len(rawArgs))
	for i, v := range rawArgs {
		s, ok := v.(string)
		if !ok {
			writeGatewayJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("invalid request: bad arg #%d: not a string", i)})
			return
		}
		args[i] = s
	}
	if code, verr := validateGatewayArgs(args); verr != nil {
		writeGatewayJSON(w, code, map[string]any{"error": verr.Error()})
		return
	}
	var stdinText string
	if rawStdin, exists := d["stdin"]; exists && rawStdin != nil {
		s, ok := rawStdin.(string)
		if !ok {
			writeGatewayJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request: stdin must be a string"})
			return
		}
		stdinText = s
		if code, serr := validateGatewayStdin(args, stdinText); serr != nil {
			writeGatewayJSON(w, code, map[string]any{"error": serr.Error()})
			return
		}
	}

	isAsync, _ := d["async"].(bool)
	mode := "sync"
	if isAsync {
		mode = "async"
	}
	g.log.Info("gateway run", "mode", mode, "args", args, "has_stdin", stdinText != "")

	if isAsync {
		jid, err := g.startAsyncJob(args, stdinText)
		if err != nil {
			writeGatewayJSON(w, http.StatusTooManyRequests, map[string]any{"error": err.Error()})
			return
		}
		writeGatewayJSON(w, http.StatusAccepted, map[string]any{"job": jid})
		return
	}

	cctx, cancel := context.WithTimeout(r.Context(), g.cfg.SyncTimeout)
	defer cancel()
	stdout, stderr, exitCode, err := g.runCLI(cctx, args, stdinText)
	if errors.Is(err, context.DeadlineExceeded) {
		writeGatewayJSON(w, http.StatusGatewayTimeout, map[string]any{"error": `timeout; resubmit with "async": true and poll GET /job/<id>`})
		return
	}
	if err != nil {
		writeGatewayJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeGatewayJSON(w, http.StatusOK, map[string]any{"stdout": stdout, "stderr": stderr, "exit_code": exitCode})
}

func (g *Gateway) startAsyncJob(args []string, stdinText string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	running := 0
	var finished []*GatewayJob
	for _, j := range g.jobs {
		if j.Status == "running" {
			running++
		} else {
			finished = append(finished, j)
		}
	}
	if len(g.jobs) >= gwMaxJobs && len(finished) > 0 {
		sort.Slice(finished, func(i, j int) bool { return finished[i].Started < finished[j].Started })
		evictN := len(g.jobs) - gwMaxJobs + 10
		if evictN > len(finished) {
			evictN = len(finished)
		}
		for i := 0; i < evictN; i++ {
			delete(g.jobs, finished[i].ID)
			_ = g.state.DeleteKV(context.Background(), gwJobKVPrefix+finished[i].ID)
		}
	}
	if len(g.jobs) >= gwMaxJobs || running >= gwMaxRunningJobs {
		return "", errors.New("too many jobs")
	}
	jid := randomHexID(4)
	cpArgs := append([]string(nil), args...)
	job := &GatewayJob{ID: jid, Status: "running", Args: cpArgs, Started: gwNow()}
	g.jobs[jid] = job
	b, _ := json.Marshal(job)
	_ = g.state.SetKV(context.Background(), gwJobKVPrefix+jid, string(b))

	go func(id string, runArgs []string, in string) {
		ctx, cancel := context.WithTimeout(context.Background(), g.cfg.AsyncTimeout)
		defer cancel()
		stdout, stderr, exitCode, err := g.runCLI(ctx, runArgs, in)

		g.mu.Lock()
		defer g.mu.Unlock()
		j, ok := g.jobs[id]
		if !ok {
			return
		}
		j.Finished = gwNow()
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			j.Status = "timeout"
			j.Error = fmt.Sprintf("killed after %ds", int(g.cfg.AsyncTimeout.Seconds()))
		case err != nil:
			j.Status = "error"
			j.Error = err.Error()
		default:
			j.Status = "done"
			j.Stdout = stdout
			j.Stderr = stderr
			ec := exitCode
			j.ExitCode = &ec
		}
		jb, _ := json.Marshal(j)
		_ = g.state.SetKV(context.Background(), gwJobKVPrefix+id, string(jb))
	}(jid, cpArgs, stdinText)

	return jid, nil
}

// ---------- Friend Portal HTTP Handlers (/portal/*) ----------

const portalPageHTML = `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1"><title>追番申请</title>
<style>
:root{--bg:#f6f5f1;--fg:#1f1d1a;--mut:#75706a;--card:#fff;--line:#dcd8d0;--acc:#2f5d8a;--ok:#2d6a4f;--err:#a4352d}
@media(prefers-color-scheme:dark){:root{--bg:#171614;--fg:#ece9e3;--mut:#9a958d;--card:#201f1c;--line:#37352f;--acc:#7fb0e0;--ok:#7bc79f;--err:#e58b83}}
*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--fg);font:16px/1.6 -apple-system,"PingFang SC","Noto Sans CJK SC",sans-serif}
main{max-width:34rem;margin:0 auto;padding:12vh 16px 48px}
h1{font-size:1.4rem;margin:0 0 .3rem}p.sub{color:var(--mut);margin:0 0 1.6rem}
form{background:var(--card);border:1px solid var(--line);border-radius:8px;padding:20px}
label{display:block;font-size:.9rem;color:var(--mut);margin:0 0 .3rem}
input,textarea{width:100%;font:inherit;color:inherit;background:var(--bg);border:1px solid var(--line);border-radius:6px;padding:.6rem .7rem;margin-bottom:1rem}
textarea{min-height:7.5rem;resize:vertical}input:focus,textarea:focus{outline:2px solid var(--acc);outline-offset:1px}
button{font:inherit;background:var(--acc);color:var(--bg);border:0;border-radius:6px;padding:.6rem 1.2rem;cursor:pointer}
.msg{padding:.6rem .8rem;border-radius:6px;margin-bottom:1rem;border:1px solid var(--line)}.ok{color:var(--ok)}.err{color:var(--err)}
.top{display:flex;justify-content:space-between;align-items:baseline}.top a,.top button{color:var(--mut);background:none;padding:0;font-size:.9rem;text-decoration:underline}
small{color:var(--mut)}
</style></head><body><main>@@BODY@@</main></body></html>`

func (g *Gateway) portalPage(body string) string {
	return strings.Replace(portalPageHTML, "@@BODY@@", body, 1)
}

func (g *Gateway) portalLoginView(msg string) string {
	m := ""
	if msg != "" {
		m = `<div class="msg err">` + html.EscapeString(msg) + `</div>`
	}
	return fmt.Sprintf(`<h1>追番申请</h1><p class="sub">登录后告诉我你想追哪部番。</p>%s
<form method="post" action="%s/login"><label for="u">账号</label><input id="u" name="user" autocomplete="username" required>
<label for="p">密码</label><input id="p" name="password" type="password" autocomplete="current-password" required>
<button>登录</button></form>`, m, g.cfg.PortalPrefix)
}

func (g *Gateway) portalFormView(user, csrf, msg string, ok bool) string {
	m := ""
	if msg != "" {
		cls := "err"
		if ok {
			cls = "ok"
		}
		m = fmt.Sprintf(`<div class="msg %s">%s</div>`, cls, html.EscapeString(msg))
	}
	return fmt.Sprintf(`<div class="top"><h1>想追什么番？</h1><form method="post" action="%s/logout" style="all:unset"><input type="hidden" name="csrf" value="%s"><button>退出（%s）</button></form></div>
<p class="sub">用自然语言写就行，比如作品名、第几季、想要的字幕组。我会每天早上统一处理。</p>%s
<form method="post" action="%s/submit"><input type="hidden" name="csrf" value="%s">
<label for="t">你的需求</label><textarea id="t" name="text" maxlength="%d" required placeholder="例：想追《某某》第二季，最好有简体中文字幕"></textarea>
<button>提交</button> <small>最多 %d 字，每天最多 %d 条</small></form>`,
		g.cfg.PortalPrefix, html.EscapeString(csrf), html.EscapeString(user),
		m, g.cfg.PortalPrefix, html.EscapeString(csrf), gwMaxText, gwMaxText, gwPerWhoPerDay)
}

func writePortalHTML(w http.ResponseWriter, status int, body, cookie, location string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	if cookie != "" {
		w.Header().Set("Set-Cookie", cookie)
	}
	if location != "" {
		w.Header().Set("Location", location)
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func portalClientIP(r *http.Request) string {
	if cf := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); cf != "" {
		return cf
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}

func portalSameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	if _, rest, ok := strings.Cut(origin, "//"); ok {
		return rest == r.Host
	}
	return origin == r.Host
}

func (g *Gateway) portalSession(r *http.Request) (string, string) {
	c, err := r.Cookie("lp_sess")
	if err != nil || c.Value == "" {
		return "", ""
	}
	return c.Value, g.readPortalSession(c.Value)
}

func (g *Gateway) handlePortal(w http.ResponseWriter, r *http.Request) {
	sub := strings.TrimPrefix(r.URL.Path, g.cfg.PortalPrefix)
	if sub == "" {
		sub = "/"
	}
	switch r.Method {
	case http.MethodGet:
		if sub == "/health" {
			writePortalHTML(w, http.StatusOK, "ok", "", "")
			return
		}
		if sub != "/" {
			writePortalHTML(w, http.StatusNotFound, g.portalPage("<h1>404</h1>"), "", "")
			return
		}
		sess, user := g.portalSession(r)
		if user != "" {
			writePortalHTML(w, http.StatusOK, g.portalPage(g.portalFormView(user, g.portalCSRF(sess), "", true)), "", "")
		} else {
			writePortalHTML(w, http.StatusOK, g.portalPage(g.portalLoginView("")), "", "")
		}

	case http.MethodPost:
		if !portalSameOrigin(r) {
			writePortalHTML(w, http.StatusForbidden, g.portalPage("<h1>403</h1>"), "", "")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, portalMaxFormBody)
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			writePortalHTML(w, http.StatusBadRequest, g.portalPage("<h1>400</h1>"), "", "")
			return
		}
		form, err := url.ParseQuery(string(raw))
		if err != nil {
			writePortalHTML(w, http.StatusBadRequest, g.portalPage("<h1>400</h1>"), "", "")
			return
		}

		if sub == "/login" {
			g.handlePortalLogin(w, r, form)
			return
		}
		sess, user := g.portalSession(r)
		if user == "" || subtle.ConstantTimeCompare([]byte(form.Get("csrf")), []byte(g.portalCSRF(sess))) != 1 {
			writePortalHTML(w, http.StatusSeeOther, "", "", g.cfg.PortalPrefix+"/")
			return
		}
		if sub == "/logout" {
			ck := fmt.Sprintf("lp_sess=; Max-Age=0; Path=%s; HttpOnly; Secure; SameSite=Lax", g.cfg.PortalPrefix)
			writePortalHTML(w, http.StatusSeeOther, "", ck, g.cfg.PortalPrefix+"/")
			return
		}
		if sub == "/submit" {
			text := strings.TrimSpace(form.Get("text"))
			if text == "" || utf8.RuneCountInString(text) > gwMaxText {
				msg := fmt.Sprintf("请输入 1 到 %d 字的内容。", gwMaxText)
				writePortalHTML(w, http.StatusBadRequest, g.portalPage(g.portalFormView(user, g.portalCSRF(sess), msg, false)), "", "")
				return
			}
			_, err := g.submitQueueItem(r.Context(), user, text)
			if err != nil {
				msg := "提交失败，请稍后再试。"
				if errors.Is(err, errDailyLimit) {
					msg = "今天提交得有点多了，明天再来吧。"
				} else if errors.Is(err, errQueueFull) {
					msg = "待处理队列已满，请稍后再试。"
				}
				writePortalHTML(w, http.StatusOK, g.portalPage(g.portalFormView(user, g.portalCSRF(sess), msg, false)), "", "")
				return
			}
			writePortalHTML(w, http.StatusOK, g.portalPage(g.portalFormView(user, g.portalCSRF(sess), "已收到，明早统一处理。", true)), "", "")
			return
		}
		writePortalHTML(w, http.StatusNotFound, g.portalPage("<h1>404</h1>"), "", "")

	default:
		writePortalHTML(w, http.StatusMethodNotAllowed, g.portalPage("<h1>405</h1>"), "", "")
	}
}

func (g *Gateway) handlePortalLogin(w http.ResponseWriter, r *http.Request, form url.Values) {
	ip := portalClientIP(r)
	now := time.Now()
	g.mu.Lock()
	recent := g.fails[ip][:0]
	for _, ts := range g.fails[ip] {
		if now.Sub(ts) < portalFailWindow {
			recent = append(recent, ts)
		}
	}
	g.fails[ip] = recent
	locked := len(recent) >= portalFailLimit
	g.mu.Unlock()

	if locked {
		writePortalHTML(w, http.StatusTooManyRequests, g.portalPage(g.portalLoginView("尝试次数过多，请 10 分钟后再试。")), "", "")
		return
	}

	user := strings.TrimSpace(form.Get("user"))
	if runes := []rune(user); len(runes) > gwMaxWho {
		user = string(runes[:gwMaxWho])
	}
	var record string
	if user != "" {
		rec, ok, _ := g.state.GetKV(r.Context(), portalUserKVPrefix+user)
		if ok {
			record = rec
		}
	}
	if user != "" && verifyPortalPasswordRecord(record, form.Get("password")) {
		ck := fmt.Sprintf("lp_sess=%s; Max-Age=%d; Path=%s; HttpOnly; Secure; SameSite=Lax",
			g.makePortalSession(user), int(portalSessionTTL.Seconds()), g.cfg.PortalPrefix)
		g.log.Info("portal login ok", "user", user, "ip", ip)
		writePortalHTML(w, http.StatusSeeOther, "", ck, g.cfg.PortalPrefix+"/")
		return
	}
	g.mu.Lock()
	g.fails[ip] = append(g.fails[ip], now)
	g.mu.Unlock()
	g.log.Warn("portal login fail", "user", user, "ip", ip)
	writePortalHTML(w, http.StatusUnauthorized, g.portalPage(g.portalLoginView("账号或密码不对。")), "", "")
}

// ---------- CLI Management RPC Handlers (gateway & portal) ----------

type gatewayQueueParams struct {
	Status string `json:"status,omitempty"`
}

func (s *Service) gatewayQueue(ctx context.Context, r Request) (any, error) {
	var p gatewayQueueParams
	_ = decodeParams(r.Params, &p)
	items, err := loadQueueItems(ctx, s.CLIState)
	if err != nil {
		return nil, err
	}
	out := make([]GatewayQueueItem, 0, len(items))
	for _, it := range items {
		if p.Status == "" || it.Status == p.Status {
			out = append(out, it)
		}
	}
	return map[string]any{"count": len(out), "items": out}, nil
}

type gatewayResolveParams struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Note   string `json:"note,omitempty"`
}

func (s *Service) gatewayResolve(ctx context.Context, r Request) (any, error) {
	var p gatewayResolveParams
	if err := decodeParams(r.Params, &p); err != nil || p.ID == "" {
		return nil, errors.New("gateway resolve 需要队列项 ID 与 --status")
	}
	item, err := resolveQueueItem(ctx, s.CLIState, p.ID, p.Status, p.Note)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("未找到队列项：%s", p.ID)
		}
		return nil, err
	}
	return item, nil
}

type gatewayJobsParams struct {
	JobID string `json:"job_id,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

func (s *Service) gatewayJobs(ctx context.Context, r Request) (any, error) {
	if s.CLIState == nil {
		return nil, errors.New("CLI 状态存储未就绪")
	}
	var p gatewayJobsParams
	_ = decodeParams(r.Params, &p)
	if p.JobID != "" {
		raw, ok, err := s.CLIState.GetKV(ctx, gwJobKVPrefix+p.JobID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("未找到网关任务：%s", p.JobID)
		}
		var j GatewayJob
		if err := json.Unmarshal([]byte(raw), &j); err != nil {
			return nil, err
		}
		return j, nil
	}
	entries, err := s.CLIState.ListKVPrefix(ctx, gwJobKVPrefix)
	if err != nil {
		return nil, err
	}
	jobs := make([]GatewayJob, 0, len(entries))
	for _, e := range entries {
		var j GatewayJob
		if json.Unmarshal([]byte(e.Value), &j) == nil && j.ID != "" {
			jobs = append(jobs, j)
		}
	}
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].Started > jobs[j].Started })
	if p.Limit > 0 && len(jobs) > p.Limit {
		jobs = jobs[:p.Limit]
	}
	return map[string]any{"count": len(jobs), "jobs": jobs}, nil
}

type gatewayImportParams struct {
	QueueItems []GatewayQueueItem    `json:"queue_items,omitempty"`
	Jobs       map[string]GatewayJob `json:"jobs,omitempty"`
	Users      map[string]string     `json:"users,omitempty"`
}

func (s *Service) gatewayImport(ctx context.Context, r Request) (any, error) {
	if s.CLIState == nil {
		return nil, errors.New("CLI 状态存储未就绪")
	}
	var p gatewayImportParams
	if err := decodeParams(r.Params, &p); err != nil {
		return nil, errors.New("导入数据格式无效")
	}
	importedQueue, importedJobs, importedUsers := 0, 0, 0
	if len(p.QueueItems) > 0 {
		existing, err := loadQueueItems(ctx, s.CLIState)
		if err != nil {
			return nil, err
		}
		seen := map[string]bool{}
		for _, it := range existing {
			seen[it.ID] = true
		}
		for _, it := range p.QueueItems {
			if it.ID != "" && !seen[it.ID] {
				seen[it.ID] = true
				existing = append(existing, it)
				importedQueue++
			}
		}
		if err := saveQueueItems(ctx, s.CLIState, existing); err != nil {
			return nil, err
		}
	}
	for id, j := range p.Jobs {
		if j.ID == "" {
			j.ID = id
		}
		if j.ID == "" {
			continue
		}
		b, _ := json.Marshal(j)
		if err := s.CLIState.SetKV(ctx, gwJobKVPrefix+j.ID, string(b)); err != nil {
			return nil, err
		}
		importedJobs++
	}
	for user, hash := range p.Users {
		user = strings.TrimSpace(user)
		if user == "" || !strings.HasPrefix(hash, "scrypt$") {
			continue
		}
		if err := s.CLIState.SetKV(ctx, portalUserKVPrefix+user, hash); err != nil {
			return nil, err
		}
		importedUsers++
	}
	return map[string]any{
		"success":        true,
		"imported_queue": importedQueue,
		"imported_jobs":  importedJobs,
		"imported_users": importedUsers,
	}, nil
}

type portalUserParams struct {
	Username string `json:"username"`
	Password string `json:"password,omitempty"`
}

func (s *Service) portalUserList(ctx context.Context, _ Request) (any, error) {
	if s.CLIState == nil {
		return nil, errors.New("CLI 状态存储未就绪")
	}
	entries, err := s.CLIState.ListKVPrefix(ctx, portalUserKVPrefix)
	if err != nil {
		return nil, err
	}
	users := make([]string, 0, len(entries))
	for _, e := range entries {
		users = append(users, strings.TrimPrefix(e.Key, portalUserKVPrefix))
	}
	sort.Strings(users)
	return map[string]any{"count": len(users), "users": users}, nil
}

func (s *Service) portalUserAdd(ctx context.Context, r Request) (any, error) {
	if s.CLIState == nil {
		return nil, errors.New("CLI 状态存储未就绪")
	}
	var p portalUserParams
	if err := decodeParams(r.Params, &p); err != nil || strings.TrimSpace(p.Username) == "" {
		return nil, errors.New("portal user add 需要用户名")
	}
	user := strings.TrimSpace(p.Username)
	if utf8.RuneCountInString(user) > gwMaxWho {
		return nil, errors.New("用户名过长")
	}
	pw := p.Password
	generated := false
	if pw == "" {
		raw := make([]byte, 9)
		_, _ = rand.Read(raw)
		pw = base64.RawURLEncoding.EncodeToString(raw)
		generated = true
	}
	hash, err := hashPortalPassword(pw)
	if err != nil {
		return nil, err
	}
	if err := s.CLIState.SetKV(ctx, portalUserKVPrefix+user, hash); err != nil {
		return nil, err
	}
	return map[string]any{"success": true, "username": user, "password": pw, "generated": generated}, nil
}

func (s *Service) portalUserDel(ctx context.Context, r Request) (any, error) {
	if s.CLIState == nil {
		return nil, errors.New("CLI 状态存储未就绪")
	}
	var p portalUserParams
	if err := decodeParams(r.Params, &p); err != nil || strings.TrimSpace(p.Username) == "" {
		return nil, errors.New("portal user del 需要用户名")
	}
	user := strings.TrimSpace(p.Username)
	if err := s.CLIState.DeleteKV(ctx, portalUserKVPrefix+user); err != nil {
		return nil, err
	}
	return map[string]any{"success": true, "removed": user}, nil
}
