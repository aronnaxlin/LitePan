package builtin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"litepan/internal/store"
)

func setupGatewayTest(t *testing.T, runner func(context.Context, []string) (string, string, int, error)) (*Gateway, *Service, int64) {
	t.Helper()
	svc, _, accID := setupStage2Env(t)
	gw, err := NewGateway(t.Context(), svc.CLIState, GatewayConfig{
		AdminToken:          "adm-tok-secret",
		QueueToken:          "q-tok-secret",
		PortalSessionSecret: "sess-secret-key",
		PortalPrefix:        "/portal",
		DataDir:             t.TempDir(),
		SyncTimeout:         2 * time.Second,
		AsyncTimeout:        5 * time.Second,
		ExecRunner:          runner,
	})
	if err != nil {
		t.Fatalf("NewGateway failed: %v", err)
	}
	return gw, svc, accID
}

func TestGatewayArgValidation(t *testing.T) {
	okCases := [][]string{
		{"--json", "sub", "run", "seitokai-ana", "--commit", "--publish", "--detach"},
		{"ls", "/Animate/葬送的芙莉莲 (2023) {tmdb-209867}"},
		{"offline", "add", "magnet:?xt=urn:btih:" + strings.Repeat("a", 40) + "&tr=" + strings.Repeat("x", 1500)},
		{"share", "ls", "https://115cdn.com/s/swl7fq033r4?password=z128#"},
		{"share", "save", "【115分享】哈利·波特\nhttps://115cdn.com/s/swl7fq033r4?password=z128#\n提取码：z128", "--to", "/云下载", "--json"},
		{"share", "ls", "-", "--json"},
		{"organize", "apply", "-", "--json"},
		{"--skill", "organize"},
		{"status", "--account", "2"},
	}
	for _, args := range okCases {
		if code, err := validateGatewayArgs(args); err != nil {
			t.Errorf("validateGatewayArgs(%v) rejected unexpectedly (%d): %v", args, code, err)
		}
	}

	denyCases := []struct {
		args []string
		want int
	}{
		{[]string{}, http.StatusBadRequest},
		{[]string{"   "}, http.StatusBadRequest},
		{[]string{"ls", "bad\x00name"}, http.StatusBadRequest},
		{[]string{"ls", "bidi\u202ename"}, http.StatusBadRequest},
		{[]string{"ls", strings.Repeat("a", gwMaxArgLen+1)}, http.StatusBadRequest},
		{[]string{"login", "--host", "https://ex.com"}, http.StatusForbidden},
		{[]string{"--json", "config"}, http.StatusForbidden},
		{[]string{"--account", "1", "upload", "add", "/etc/passwd"}, http.StatusForbidden},
		{[]string{"share", "login"}, http.StatusForbidden},
		{[]string{"share", "--account", "1", "logout"}, http.StatusForbidden},
		{[]string{"tmdb", "login", "--token", "abc"}, http.StatusForbidden},
		{[]string{"gateway", "queue"}, http.StatusForbidden},
		{[]string{"portal", "user", "add", "evil"}, http.StatusForbidden},
		{[]string{"status", "--host=https://evil.example"}, http.StatusForbidden},
		{[]string{"--data-dir", "/tmp", "status"}, http.StatusForbidden},
		{[]string{"serve", "--listen", ":9999"}, http.StatusForbidden},
	}
	for _, tc := range denyCases {
		code, err := validateGatewayArgs(tc.args)
		if err == nil || code != tc.want {
			t.Errorf("validateGatewayArgs(%v) got (%d, %v), want %d", tc.args, code, err, tc.want)
		}
	}

	// Stdin validation: allowed only for share ls -, share save -, organize apply -
	for _, okArgs := range [][]string{
		{"share", "ls", "-", "--json"},
		{"share", "save", "-", "--to", "/云下载", "--commit"},
		{"organize", "apply", "-", "--commit"},
	} {
		if code, err := validateGatewayStdin(okArgs, "hello\nworld"); err != nil {
			t.Errorf("validateGatewayStdin(%v) failed (%d): %v", okArgs, code, err)
		}
	}
	for _, badArgs := range [][]string{
		{"status"},
		{"share", "ls", "https://115cdn.com/s/abc"},
		{"organize", "apply", "/tmp/p.json"},
	} {
		if code, err := validateGatewayStdin(badArgs, "payload"); err == nil || code != http.StatusForbidden {
			t.Errorf("validateGatewayStdin(%v) got (%d, %v), want 403", badArgs, code, err)
		}
	}
	if _, err := parseShare("https://115cdn.com/s/swl7fq033r4?password=Z128#\n提取码：z128", ""); err != nil {
		t.Fatalf("parseShare case-insensitive duplicate password failed: %v", err)
	}
}

func TestGatewayHTTPRunAndJobs(t *testing.T) {
	gw, _, _ := setupGatewayTest(t, func(ctx context.Context, args []string) (string, string, int, error) {
		if len(args) > 0 && args[0] == "slow" {
			select {
			case <-ctx.Done():
				return "", "", -1, context.DeadlineExceeded
			case <-time.After(10 * time.Second):
				return "done", "", 0, nil
			}
		}
		return `{"ok":true,"args":` + string(mustMarshal(args)) + `}`, "", 0, nil
	})
	h := gw.Handler()

	// Health requires no auth
	req := httptest.NewRequest("GET", "/health", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("/health got %d %s", rec.Code, rec.Body.String())
	}

	// /run requires admin token (QUEUE_TOKEN must be rejected)
	req = httptest.NewRequest("POST", "/run", strings.NewReader(`{"args":["status"]}`))
	req.Header.Set("Authorization", "Bearer q-tok-secret")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Fatalf("/run with queue token got %d", rec.Code)
	}

	// Sync /run
	req = httptest.NewRequest("POST", "/run", strings.NewReader(`{"args":["status","--json"]}`))
	req.Header.Set("Authorization", "Bearer adm-tok-secret")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("sync /run got %d %s", rec.Code, rec.Body.String())
	}
	var syncRes struct {
		Stdout   string `json:"stdout"`
		ExitCode int    `json:"exit_code"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &syncRes)
	if syncRes.ExitCode != 0 || !strings.Contains(syncRes.Stdout, `"status"`) {
		t.Fatalf("unexpected sync result: %+v", syncRes)
	}

	// Sync timeout -> 504
	gw.cfg.SyncTimeout = 50 * time.Millisecond
	req = httptest.NewRequest("POST", "/run", strings.NewReader(`{"args":["slow"]}`))
	req.Header.Set("Authorization", "Bearer adm-tok-secret")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 504 {
		t.Fatalf("timeout /run got %d %s", rec.Code, rec.Body.String())
	}
	gw.cfg.SyncTimeout = 2 * time.Second

	// Async /run + poll /job/<id>
	req = httptest.NewRequest("POST", "/run", strings.NewReader(`{"args":["ls","/"],"async":true}`))
	req.Header.Set("Authorization", "Bearer adm-tok-secret")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 202 {
		t.Fatalf("async /run got %d %s", rec.Code, rec.Body.String())
	}
	var jobResp struct {
		Job string `json:"job"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &jobResp)
	if jobResp.Job == "" {
		t.Fatal("missing job id")
	}

	var polled GatewayJob
	for i := 0; i < 40; i++ {
		req = httptest.NewRequest("GET", "/job/"+jobResp.Job, nil)
		req.Header.Set("Authorization", "Bearer adm-tok-secret")
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code == 200 {
			_ = json.Unmarshal(rec.Body.Bytes(), &polled)
			if polled.Status == "done" {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if polled.Status != "done" || polled.ExitCode == nil || *polled.ExitCode != 0 {
		t.Fatalf("async job did not complete cleanly: %+v", polled)
	}

	// Simulated restart: a persisted running job becomes "lost"
	runningJob := GatewayJob{ID: "deadbeef", Status: "running", Args: []string{"status"}, Started: gwNow()}
	b, _ := json.Marshal(runningJob)
	_ = gw.state.SetKV(t.Context(), gwJobKVPrefix+"deadbeef", string(b))
	gw2, err := NewGateway(t.Context(), gw.state, gw.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if gw2.jobs["deadbeef"] == nil || gw2.jobs["deadbeef"].Status != "lost" {
		t.Fatalf("expected interrupted running job to be marked lost, got %+v", gw2.jobs["deadbeef"])
	}
}

func TestGatewayQueueAndFriendPortal(t *testing.T) {
	gw, svc, accID := setupGatewayTest(t, nil)
	ctx := t.Context()
	h := gw.Handler()

	// Create portal user via built-in CLI RPC
	addOut, err := svc.Execute(ctx, Request{
		Command: "portal user add",
		Account: accID,
		Params:  mustMarshal(portalUserParams{Username: "alice", Password: "my-secret-pw"}),
	})
	if err != nil || addOut.(map[string]any)["username"] != "alice" {
		t.Fatalf("portal user add failed: %v %+v", err, addOut)
	}
	listOut, err := svc.Execute(ctx, Request{Command: "portal user list", Account: accID})
	if err != nil || listOut.(map[string]any)["count"].(int) != 1 {
		t.Fatalf("portal user list failed: %v %+v", err, listOut)
	}

	// GET /portal/ shows login page with strict CSP
	req := httptest.NewRequest("GET", "https://pan.example.com/portal/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "追番申请") || rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("GET /portal/ failed: %d", rec.Code)
	}

	// Cross-origin POST rejected with 403
	req = httptest.NewRequest("POST", "https://pan.example.com/portal/login", strings.NewReader("user=alice&password=bad"))
	req.Host = "pan.example.com"
	req.Header.Set("Origin", "https://evil.example")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatalf("cross-origin POST got %d, want 403", rec.Code)
	}

	// Wrong password rate-limit via CF-Connecting-IP (5 fails -> 6th gets 429)
	for i := 0; i < portalFailLimit; i++ {
		form := url.Values{"user": {"alice"}, "password": {"wrong"}}.Encode()
		req = httptest.NewRequest("POST", "https://pan.example.com/portal/login", strings.NewReader(form))
		req.Host = "pan.example.com"
		req.Header.Set("CF-Connecting-IP", "203.0.113.9")
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 401 {
			t.Fatalf("fail #%d got %d, want 401", i+1, rec.Code)
		}
	}
	form := url.Values{"user": {"alice"}, "password": {"my-secret-pw"}}.Encode()
	req = httptest.NewRequest("POST", "https://pan.example.com/portal/login", strings.NewReader(form))
	req.Host = "pan.example.com"
	req.Header.Set("CF-Connecting-IP", "203.0.113.9")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 429 {
		t.Fatalf("expected 429 rate limit, got %d", rec.Code)
	}

	// Valid login from a clean IP
	req = httptest.NewRequest("POST", "https://pan.example.com/portal/login", strings.NewReader(form))
	req.Host = "pan.example.com"
	req.Header.Set("CF-Connecting-IP", "198.51.100.2")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 303 {
		t.Fatalf("valid login got %d", rec.Code)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 || cookies[0].Name != "lp_sess" {
		t.Fatalf("missing lp_sess cookie: %+v", cookies)
	}
	sessCookie := cookies[0]

	// GET /portal/ with cookie -> extract CSRF token
	req = httptest.NewRequest("GET", "https://pan.example.com/portal/", nil)
	req.AddCookie(sessCookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "退出（alice）") {
		t.Fatalf("authenticated GET /portal/ failed: %d", rec.Code)
	}
	reCSRF := regexp.MustCompile(`name="csrf" value="([0-9a-f]+)"`)
	m := reCSRF.FindStringSubmatch(rec.Body.String())
	if len(m) < 2 {
		t.Fatalf("CSRF token not found in form")
	}
	csrf := m[1]

	// POST /portal/submit -> lands in gateway queue!
	subForm := url.Values{"csrf": {csrf}, "text": {"想追葬送的芙莉莲第二季，简繁字幕"}}.Encode()
	req = httptest.NewRequest("POST", "https://pan.example.com/portal/submit", strings.NewReader(subForm))
	req.Host = "pan.example.com"
	req.AddCookie(sessCookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "已收到") {
		t.Fatalf("portal submit failed: %d %s", rec.Code, rec.Body.String())
	}

	// Admin GET /queue?status=pending sees Alice's item
	req = httptest.NewRequest("GET", "/queue?status=pending", nil)
	req.Header.Set("Authorization", "Bearer adm-tok-secret")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("GET /queue got %d", rec.Code)
	}
	var qList struct {
		Items []GatewayQueueItem `json:"items"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &qList)
	if len(qList.Items) != 1 || qList.Items[0].Who != "alice" {
		t.Fatalf("unexpected queue items: %+v", qList.Items)
	}
	qid := qList.Items[0].ID

	// Admin resolves queue item via POST /queue/<id>
	req = httptest.NewRequest("POST", "/queue/"+qid, bytes.NewBufferString(`{"status":"done","note":"已加订阅"}`))
	req.Header.Set("Authorization", "Bearer adm-tok-secret")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"status":"done"`) {
		t.Fatalf("POST /queue/%s got %d %s", qid, rec.Code, rec.Body.String())
	}

	// Submit via QUEUE_TOKEN directly + verify daily 10/user cap
	for i := 0; i < gwPerWhoPerDay; i++ {
		req = httptest.NewRequest("POST", "/queue", bytes.NewBufferString(`{"who":"bob","text":"req"}`))
		req.Header.Set("Authorization", "Bearer q-tok-secret")
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 201 {
			t.Fatalf("bob submit #%d got %d %s", i+1, rec.Code, rec.Body.String())
		}
	}
	req = httptest.NewRequest("POST", "/queue", bytes.NewBufferString(`{"who":"bob","text":"one too many"}`))
	req.Header.Set("Authorization", "Bearer q-tok-secret")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 429 {
		t.Fatalf("expected 429 on 11th daily submit, got %d", rec.Code)
	}

	// Legacy import (users + queue + jobs)
	hash, _ := hashPortalPassword("legacy-pw")
	impOut, err := svc.Execute(ctx, Request{
		Command: "gateway import",
		Account: accID,
		Params: mustMarshal(gatewayImportParams{
			QueueItems: []GatewayQueueItem{{ID: "leg1", Who: "carol", Text: "legacy req", Created: gwNow(), Status: "pending"}},
			Jobs:       map[string]GatewayJob{"job1": {ID: "job1", Status: "done", Args: []string{"status"}, Started: gwNow()}},
			Users:      map[string]string{"carol": hash},
		}),
	})
	if err != nil {
		t.Fatalf("gateway import failed: %v", err)
	}
	im := impOut.(map[string]any)
	if im["imported_queue"].(int) != 1 || im["imported_jobs"].(int) != 1 || im["imported_users"].(int) != 1 {
		t.Fatalf("unexpected import counts: %+v", im)
	}
	storedRec, ok, _ := svc.CLIState.GetKV(ctx, portalUserKVPrefix+"carol")
	if !ok || !verifyPortalPasswordRecord(storedRec, "legacy-pw") {
		t.Fatal("imported scrypt user hash failed verification")
	}

	// CLI parser & borderless help checks for gateway / portal
	for _, argv := range [][]string{
		{"gateway", "queue", "--status", "pending"},
		{"gateway", "resolve", "abc123", "--status", "done", "--note", "ok"},
		{"gateway", "jobs", "-n", "10"},
		{"gateway", "job", "job1"},
		{"gateway", "import", "--queue", "/tmp/q.json", "--users", "/tmp/u.json"},
		{"portal", "user", "list"},
		{"portal", "user", "add", "dave", "-p", "pw"},
		{"portal", "user", "del", "dave"},
	} {
		if _, err := parseCLI(argv); err != nil {
			t.Errorf("parseCLI(%v) failed: %v", argv, err)
		}
	}
	for _, text := range []string{helpFor("gateway"), helpFor("portal")} {
		for _, bad := range []string{"┌", "│", "===", "---"} {
			if strings.Contains(text, bad) {
				t.Errorf("help text should stay borderless, found %q", bad)
			}
		}
	}
	var _ *store.CLIState = svc.CLIState
}
