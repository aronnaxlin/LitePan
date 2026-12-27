package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const cliConfigKVKey = "cli_config"

// ---------- Server-side CLI configuration (stored in cli_kv) ----------

type cliConfig struct {
	FetcherBase         string   `json:"fetcher_base,omitempty"`
	VerifyAttempts      int      `json:"verify_attempts,omitempty"`
	PipelineCacheConfig int64    `json:"pipeline_cache_config,omitempty"`
	PipelineStrmTask    int64    `json:"pipeline_strm_task,omitempty"`
	PipelineEmbyLibrary string   `json:"pipeline_emby_library,omitempty"`
	IgnoreDirs          []string `json:"ignore_dirs,omitempty"`
}

func (s *Service) loadCLIConfig(ctx context.Context) cliConfig {
	var cfg cliConfig
	if s.CLIState == nil {
		return cfg
	}
	raw, ok, err := s.CLIState.GetKV(ctx, cliConfigKVKey)
	if err != nil || !ok || strings.TrimSpace(raw) == "" {
		return cfg
	}
	_ = json.Unmarshal([]byte(raw), &cfg)
	return cfg
}

func (s *Service) saveCLIConfig(ctx context.Context, cfg cliConfig) error {
	if s.CLIState == nil {
		return errors.New("CLI 状态存储未就绪")
	}
	b, _ := json.Marshal(cfg)
	return s.CLIState.SetKV(ctx, cliConfigKVKey, string(b))
}

type cliConfigParams struct {
	FetcherBase         *string  `json:"fetcher_base,omitempty"`
	VerifyAttempts      *int     `json:"verify_attempts,omitempty"`
	PipelineCacheConfig *int64   `json:"pipeline_cache_config,omitempty"`
	PipelineStrmTask    *int64   `json:"pipeline_strm_task,omitempty"`
	PipelineEmbyLibrary *string  `json:"pipeline_emby_library,omitempty"`
	AddIgnore           []string `json:"add_ignore,omitempty"`
	RemoveIgnore        []string `json:"remove_ignore,omitempty"`
}

func (s *Service) cliConfigCmd(ctx context.Context, r Request) (any, error) {
	var p cliConfigParams
	_ = decodeParams(r.Params, &p)
	cfg := s.loadCLIConfig(ctx)
	changed := false

	if p.FetcherBase != nil {
		cfg.FetcherBase = strings.TrimRight(strings.TrimSpace(*p.FetcherBase), "/")
		changed = true
	}
	if p.VerifyAttempts != nil {
		if *p.VerifyAttempts < 0 {
			return nil, errors.New("verify_attempts 不能为负数")
		}
		cfg.VerifyAttempts = *p.VerifyAttempts
		changed = true
	}
	if p.PipelineCacheConfig != nil {
		cfg.PipelineCacheConfig = *p.PipelineCacheConfig
		changed = true
	}
	if p.PipelineStrmTask != nil {
		cfg.PipelineStrmTask = *p.PipelineStrmTask
		changed = true
	}
	if p.PipelineEmbyLibrary != nil {
		cfg.PipelineEmbyLibrary = strings.TrimSpace(*p.PipelineEmbyLibrary)
		changed = true
	}
	if len(p.AddIgnore) > 0 {
		seen := map[string]bool{}
		for _, cur := range cfg.IgnoreDirs {
			seen[cur] = true
		}
		for _, pat := range p.AddIgnore {
			pat = strings.TrimSpace(pat)
			if pat != "" && !seen[pat] {
				seen[pat] = true
				cfg.IgnoreDirs = append(cfg.IgnoreDirs, pat)
				changed = true
			}
		}
	}
	if len(p.RemoveIgnore) > 0 {
		rm := map[string]bool{}
		for _, pat := range p.RemoveIgnore {
			rm[strings.TrimSpace(pat)] = true
		}
		kept := make([]string, 0, len(cfg.IgnoreDirs))
		for _, cur := range cfg.IgnoreDirs {
			if rm[cur] {
				changed = true
				continue
			}
			kept = append(kept, cur)
		}
		cfg.IgnoreDirs = kept
	}
	if changed {
		if err := s.saveCLIConfig(ctx, cfg); err != nil {
			return nil, err
		}
	}

	effectiveFetcher := cfg.FetcherBase
	if effectiveFetcher == "" {
		effectiveFetcher = defaultFetcherBase
	}
	effectiveVerify := cfg.VerifyAttempts
	if effectiveVerify <= 0 {
		effectiveVerify = 12
	}
	ignore := cfg.IgnoreDirs
	if ignore == nil {
		ignore = []string{}
	}
	return map[string]any{
		"fetcher_base":          effectiveFetcher,
		"verify_attempts":       effectiveVerify,
		"pipeline_cache_config": cfg.PipelineCacheConfig,
		"pipeline_strm_task":    cfg.PipelineStrmTask,
		"pipeline_emby_library": cfg.PipelineEmbyLibrary,
		"ignore_dirs":           ignore,
	}, nil
}

// ---------- Client-side remote auth & preferences (remote.json) ----------

type remoteConfig struct {
	Host      string `json:"host,omitempty"`
	Cookie    string `json:"cookie,omitempty"`
	AccountID int64  `json:"account_id,omitempty"`
}

func cliConfigDir() string {
	if env := strings.TrimSpace(os.Getenv("LITEPAN_CONFIG_DIR")); env != "" {
		return env
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".litepan-cli"
	}
	return filepath.Join(home, ".config", "litepan-cli")
}

func remoteConfigPath() string {
	return filepath.Join(cliConfigDir(), "remote.json")
}

func loadRemoteConfig() remoteConfig {
	var rc remoteConfig
	raw, err := os.ReadFile(remoteConfigPath())
	if err != nil {
		return rc
	}
	_ = json.Unmarshal(raw, &rc)
	return rc
}

func saveRemoteConfig(rc remoteConfig) error {
	dir := cliConfigDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(rc, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return os.WriteFile(remoteConfigPath(), b, 0o600)
}

type loginOpts struct {
	Host     string
	Username string
	Password string
	Code     string
	Account  int64
}

func runLoginClient(opts loginOpts) (map[string]any, error) {
	host := strings.TrimSpace(opts.Host)
	if host == "" {
		host = strings.TrimSpace(loadRemoteConfig().Host)
	}
	if host == "" {
		return nil, errors.New("远程登录需要 --host https://...（本机服务请直接使用默认 Unix Socket，无需登录）")
	}
	u, err := url.Parse(host)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("远程地址需要 HTTPS（如 https://pan.example.com）")
	}
	return runLoginWithClient(strings.TrimRight(host, "/"), opts, &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	})
}

func runLoginWithClient(base string, opts loginOpts, client *http.Client) (map[string]any, error) {
	username := strings.TrimSpace(opts.Username)
	password := opts.Password
	if username == "" {
		username = "admin"
	}
	if password == "" {
		info, err := os.Stdin.Stat()
		if err == nil && info.Mode()&os.ModeCharDevice == 0 {
			b, rerr := io.ReadAll(io.LimitReader(os.Stdin, 4096))
			if rerr == nil {
				password = strings.TrimRight(string(b), "\r\n")
			}
		}
	}
	if password == "" {
		return nil, errors.New("请通过 --password 或管道提供管理员密码")
	}

	postLogin := func(form url.Values) (string, map[string]any, error) {
		req, err := http.NewRequest(http.MethodPost, base+"/api/auth/login", strings.NewReader(form.Encode()))
		if err != nil {
			return "", nil, err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := client.Do(req)
		if err != nil {
			return "", nil, fmt.Errorf("连接 %s 失败：%w", base, err)
		}
		defer resp.Body.Close()
		var body struct {
			Success bool           `json:"success"`
			Data    map[string]any `json:"data"`
			Message string         `json:"message"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
			return "", nil, fmt.Errorf("登录响应格式无效（HTTP %d）", resp.StatusCode)
		}
		if !body.Success || resp.StatusCode != 200 {
			return "", nil, errors.New(firstNonEmpty(body.Message, fmt.Sprintf("登录失败（HTTP %d）", resp.StatusCode)))
		}
		var session string
		for _, c := range resp.Cookies() {
			if c.Name == "admin_session" && c.Value != "" {
				session = c.Value
				break
			}
		}
		return session, body.Data, nil
	}

	form := url.Values{
		"username": {username},
		"password": {password},
		"remember": {"1"},
	}
	if strings.TrimSpace(opts.Code) != "" {
		form.Set("code", strings.TrimSpace(opts.Code))
	}
	session, data, err := postLogin(form)
	if err != nil {
		return nil, err
	}
	if req2FA, _ := data["two_factor_required"].(bool); req2FA && session == "" {
		challenge := asStr(data["challenge"])
		if strings.TrimSpace(opts.Code) == "" {
			return nil, errors.New("该账号启用了两步验证，请追加 --code <6位验证码或恢复码>")
		}
		form2 := url.Values{
			"challenge": {challenge},
			"code":      {strings.TrimSpace(opts.Code)},
			"remember":  {"1"},
		}
		session, data, err = postLogin(form2)
		if err != nil {
			return nil, err
		}
	}
	if session == "" {
		return nil, errors.New("登录未返回 admin_session 会话")
	}

	rc := loadRemoteConfig()
	rc.Host = base
	rc.Cookie = session
	if opts.Account > 0 {
		rc.AccountID = opts.Account
	}
	if err := saveRemoteConfig(rc); err != nil {
		return nil, fmt.Errorf("保存远程会话失败：%w", err)
	}
	return map[string]any{
		"success":     true,
		"host":        base,
		"username":    firstNonEmpty(asStr(data["username"]), username),
		"config_path": remoteConfigPath(),
	}, nil
}

func runLogoutClient() (map[string]any, error) {
	rc := loadRemoteConfig()
	had := rc.Cookie != ""
	rc.Cookie = ""
	if err := saveRemoteConfig(rc); err != nil {
		return nil, err
	}
	return map[string]any{
		"success":        true,
		"cleared":        had,
		"config_path":    remoteConfigPath(),
		"remaining_host": rc.Host,
	}, nil
}
