// Package builtin implements the commands served by the running LitePan process.
package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"litepan/internal/automation"
	"litepan/internal/buildinfo"
	"litepan/internal/cache"
	"litepan/internal/cacheretention"
	"litepan/internal/domain"
	"litepan/internal/embyproxy"
	"litepan/internal/file"
	"litepan/internal/mediaorganize"
	"litepan/internal/offlinedownload"
	"litepan/internal/playback"
	"litepan/internal/settings"
	"litepan/internal/store"
	"litepan/internal/strm"
	"litepan/internal/strmscrape"
	"litepan/internal/upload"
)

type Request struct {
	Command  string          `json:"command"`
	Account  int64           `json:"account"`
	Text     string          `json:"text,omitempty"`
	Password string          `json:"password,omitempty"`
	CID      string          `json:"cid,omitempty"`
	To       string          `json:"to,omitempty"`
	Commit   bool            `json:"commit,omitempty"`
	Refresh  bool            `json:"refresh,omitempty"`
	Params   json.RawMessage `json:"params,omitempty"`
}

type Service struct {
	Store            *store.Store
	CLIState         *store.CLIState
	Files            *file.Service
	Profile          func(context.Context, int64) (*domain.AccountProfile, error)
	Cookies          *store.ShareCookies
	Cache            *cache.Service
	ListHits         *cache.HitTracker
	Playback         *playback.Service
	CacheRetention   *cacheretention.Service
	Strm             *strm.Service
	StrmScrape       *strmscrape.Service
	EmbyProxy        *embyproxy.Service
	OfflineDownloads *offlinedownload.Service
	Uploads          *upload.Manager
	MediaOrganize    *mediaorganize.Service
	Automation       *automation.Service
	Settings         *settings.Service

	transport       http.RoundTripper
	tmdbTransport   http.RoundTripper
	sourceTransport http.RoundTripper
	verifyAttempts  int
	verifyDelay     time.Duration
}

func (s *Service) Execute(ctx context.Context, r Request) (any, error) {
	if r.Account <= 0 {
		return nil, errors.New("账号 ID 必须是正整数")
	}
	if r.Commit && !commandAllowsCommit(r.Command) {
		return nil, errors.New("当前命令不支持 --commit")
	}
	switch r.Command {
	case "status":
		return s.status(ctx, r)
	// File commands
	case "ls":
		return s.list(ctx, r)
	case "tree":
		return s.tree(ctx, r)
	case "find":
		return s.find(ctx, r)
	case "mkdir":
		return s.mkdir(ctx, r)
	case "mv":
		return s.mv(ctx, r)
	case "rename":
		return s.rename(ctx, r)
	case "rm":
		return s.rm(ctx, r)
	case "organize history", "organize journal":
		return s.organizeHistory(ctx, r)
	case "organize undo":
		return s.organizeUndo(ctx, r)
	case "organize plan":
		return s.organizePlan(ctx, r)
	case "organize apply":
		return s.organizeApply(ctx, r)
	// Media & TMDB commands
	case "scan":
		return s.mediaScan(ctx, r)
	case "doctor":
		return s.mediaDoctor(ctx, r)
	case "intake":
		return s.mediaIntake(ctx, r)
	case "explain":
		return s.mediaExplain(ctx, r)
	case "tmdb search":
		return s.tmdbSearch(ctx, r)
	case "tmdb show":
		return s.tmdbShow(ctx, r)
	case "tmdb season":
		return s.tmdbSeason(ctx, r)
	case "tmdb name":
		return s.tmdbName(ctx, r)
	case "tmdb langs":
		return s.tmdbLangs(ctx, r)
	case "tmdb login":
		return s.tmdbLogin(ctx, r)
	// Resource source & anime fetcher commands
	case "source list":
		return s.sourceList(ctx, r)
	case "source enable", "source disable":
		return s.sourceToggle(ctx, r)
	case "source set":
		return s.sourceSet(ctx, r)
	case "source register":
		return s.sourceRegister(ctx, r)
	case "source unregister":
		return s.sourceUnregister(ctx, r)
	case "source health":
		return s.sourceHealth(ctx, r)
	case "source search":
		return s.sourceSearch(ctx, r)
	case "anime search":
		return s.animeSearch(ctx, r)
	case "anime resolve":
		return s.animeResolve(ctx, r)
	case "anime health":
		return s.animeHealth(ctx, r)
	// Subscription commands
	case "sub list":
		return s.subList(ctx, r)
	case "sub add":
		return s.subAdd(ctx, r)
	case "sub remove":
		return s.subRemove(ctx, r)
	case "sub check":
		return s.subCheck(ctx, r)
	case "sub run":
		return s.subRun(ctx, r)
	case "sub record":
		return s.subRecord(ctx, r)
	// CLI configuration
	case "config":
		return s.cliConfigCmd(ctx, r)
	// Share commands
	case "share ls", "share save":
		return s.share(ctx, r)
	case "share login", "share logout":
		return s.credentials(ctx, r)
	// Cache commands
	case "cache list":
		return s.cacheList(ctx, r)
	case "cache refresh":
		return s.cacheRefresh(ctx, r)
	case "cache stop":
		return s.cacheStop(ctx, r)
	case "cache stats":
		return s.cacheStats(ctx, r)
	case "cache clear":
		return s.cacheClear(ctx, r)
	// STRM & scrape commands
	case "strm list":
		return s.strmList(ctx, r)
	case "strm run":
		return s.strmRun(ctx, r)
	case "strm stop":
		return s.strmStop(ctx, r)
	case "strm toggle":
		return s.strmToggle(ctx, r)
	case "strm settings":
		return s.strmSettings(ctx, r)
	case "strm dir-status":
		return s.strmDirStatus(ctx, r)
	case "strm generate-here":
		return s.strmGenerateHere(ctx, r)
	case "strm scrape run":
		return s.strmScrapeRun(ctx, r)
	case "strm scrape stop":
		return s.strmScrapeStop(ctx, r)
	case "strm scrape progress":
		return s.strmScrapeProgress(ctx, r)
	case "strm scrape items":
		return s.strmScrapeItems(ctx, r)
	case "strm scrape rematch":
		return s.strmScrapeRematch(ctx, r)
	case "strm scrape rescrape":
		return s.strmScrapeRescrape(ctx, r)
	case "strm scrape mark-normal":
		return s.strmScrapeMarkNormal(ctx, r)
	case "strm scrape reindex":
		return s.strmScrapeReindex(ctx, r)
	case "strm scrape settings":
		return s.strmScrapeSettings(ctx, r)
	// Emby commands
	case "emby libraries":
		return s.embyLibraries(ctx, r)
	case "emby refresh":
		return s.embyRefresh(ctx, r)
	case "emby test":
		return s.embyTest(ctx, r)
	case "emby config":
		return s.embyConfig(ctx, r)
	// Task & Publish commands
	case "task list":
		return s.taskList(ctx, r)
	case "task health":
		return s.taskHealth(ctx, r)
	case "task bindings":
		return s.taskBindings(ctx, r)
	case "task job", "task jobs":
		return s.taskJob(ctx, r)
	case "task pipeline":
		return s.taskPipeline(ctx, r)
	case "task publish":
		return s.taskPublish(ctx, r)
	// Offline download commands
	case "offline caps":
		return s.offlineCaps(ctx, r)
	case "offline add":
		return s.offlineAdd(ctx, r)
	case "offline list":
		return s.offlineList(ctx, r)
	case "offline rm":
		return s.offlineRM(ctx, r)
	// Upload commands
	case "upload probe":
		return s.uploadProbe(ctx, r)
	case "upload list":
		return s.uploadList(ctx, r)
	case "upload pause":
		return s.uploadPause(ctx, r)
	case "upload resume":
		return s.uploadResume(ctx, r)
	case "upload rm":
		return s.uploadRM(ctx, r)
	case "upload clean":
		return s.uploadClean(ctx, r)
	case "upload concurrency":
		return s.uploadConcurrency(ctx, r)
	// Built-in Gateway & Friend Portal management
	case "gateway queue":
		return s.gatewayQueue(ctx, r)
	case "gateway resolve":
		return s.gatewayResolve(ctx, r)
	case "gateway jobs", "gateway job":
		return s.gatewayJobs(ctx, r)
	case "gateway import":
		return s.gatewayImport(ctx, r)
	case "portal user list":
		return s.portalUserList(ctx, r)
	case "portal user add":
		return s.portalUserAdd(ctx, r)
	case "portal user del":
		return s.portalUserDel(ctx, r)
	default:
		return nil, errors.New("未知命令")
	}
}

func commandAllowsCommit(cmd string) bool {
	switch cmd {
	case "share save", "mkdir", "mv", "rename", "rm", "organize undo", "organize apply", "sub run":
		return true
	default:
		return false
	}
}

func decodeParams(raw json.RawMessage, dst any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

func mustMarshal(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func redactSecrets(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			low := strings.ToLower(k)
			if strings.Contains(low, "token") || strings.Contains(low, "secret") ||
				strings.Contains(low, "password") || strings.Contains(low, "api_key") ||
				strings.Contains(low, "cookie") {
				if s, ok := val.(string); ok && s != "" {
					out[k] = "***"
					continue
				}
			}
			out[k] = redactSecrets(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = redactSecrets(item)
		}
		return out
	default:
		return v
	}
}

func (s *Service) share(ctx context.Context, r Request) (any, error) {
	params, err := parseShare(r.Text, r.Password)
	if err != nil {
		return nil, err
	}
	if r.CID == "" {
		r.CID = "0"
	}
	if r.Command == "share save" && (r.CID != "0" || r.To == "") {
		return nil, errors.New("转存全部顶层条目，需要 --to 并且不能指定子目录")
	}
	items, err := s.listShare(ctx, params, r.CID)
	if err != nil {
		return nil, err
	}
	result := map[string]any{"count": len(items), "items": items}
	if r.Command == "share ls" {
		return result, nil
	}
	if len(items) == 0 {
		return nil, errors.New("分享为空")
	}
	acc, err := s.account(ctx, r.Account)
	if err != nil {
		return nil, err
	}
	dest, err := s.directory(ctx, acc, r.To, r.Commit)
	if err != nil {
		return nil, err
	}
	if !numeric.MatchString(dest) {
		return nil, errors.New("无效的 115 目标目录")
	}
	result["destination"], result["destination_id"], result["committed"] = r.To, dest, r.Commit
	if r.Commit {
		if err := s.receive(ctx, r.Account, dest, params, items); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func (s *Service) status(ctx context.Context, r Request) (any, error) {
	info := map[string]any{"version": buildinfo.Version, "account_id": r.Account, "reachable": true, "share_cookie_configured": false}
	if s.Store == nil {
		return info, nil
	}
	acc, err := s.Store.Accounts.Get(ctx, r.Account)
	if err != nil {
		if ae, ok := domain.AsAppError(err); ok && ae.Code == domain.CodeNotFound {
			return info, nil
		}
		return nil, errors.New("读取账号失败")
	}
	info["driver_type"], info["active"] = acc.DriverType, acc.IsActive
	if st, err := s.Store.AuthStates.Get(ctx, r.Account); err == nil {
		info["auth_status"] = st.Status
	}
	if s.Cookies != nil {
		cookie, err := s.Cookies.Get(ctx, r.Account)
		if err != nil {
			return nil, errors.New("无法解密分享凭据，请检查 LitePan 密钥")
		}
		info["share_cookie_configured"] = cookie != ""
	}
	return info, nil
}

func (s *Service) credentials(ctx context.Context, r Request) (any, error) {
	if s.Cookies == nil {
		return nil, errors.New("分享凭据存储未就绪")
	}
	var cookie string
	if r.Command == "share login" {
		if _, err := s.account(ctx, r.Account); err != nil {
			return nil, err
		}
		cookie = strings.TrimSpace(r.Text)
		if err := s.checkCookie(ctx, r.Account, cookie); err != nil {
			return nil, err
		}
	}
	if err := s.Cookies.Set(ctx, r.Account, cookie); err != nil {
		return nil, errors.New("无法保存分享凭据")
	}
	return map[string]any{"success": true, "account_id": r.Account, "share_cookie_configured": cookie != ""}, nil
}

func (s *Service) account(ctx context.Context, id int64) (*domain.Account, error) {
	acc, err := s.Store.Accounts.Get(ctx, id)
	if err != nil || !acc.IsActive || acc.DriverType != "115_open" {
		return nil, errors.New("请选择已启用的 115 Open 账号")
	}
	return acc, nil
}

func (s *Service) directory(ctx context.Context, acc *domain.Account, path string, refresh bool) (string, error) {
	rootID, err := s.accountRoot(acc)
	if err != nil {
		return "", err
	}
	norm := normalizePath(path)
	id, err := s.Files.DirectoryID(ctx, acc.ID, rootID, norm, refresh)
	if err != nil {
		return "", errors.New("无法定位目标目录，请检查路径和账号授权")
	}
	return id, nil
}

func (s *Service) checkCookie(ctx context.Context, account int64, cookie string) error {
	cookies, err := http.ParseCookie(cookie)
	if err != nil || len(cookie) > 8192 {
		return errors.New("请输入完整的 115 网页 Cookie 值")
	}
	var uid string
	for _, c := range cookies {
		if c.Name == "UID" {
			if uid != "" {
				return errors.New("Cookie 包含重复 UID")
			}
			uid, _, _ = strings.Cut(c.Value, "_")
		}
	}
	if !numeric.MatchString(uid) || uid == "0" {
		return errors.New("缺少有效的 115 UID")
	}
	profile, err := s.Profile(ctx, account)
	if err != nil || profile == nil {
		return errors.New("无法通过 115 Open 核实账号")
	}
	if uid != profile.UserID {
		return errors.New("Cookie 与所选 115 Open 账号不匹配")
	}
	_, err = s.web(ctx, "/user/setting", nil, cookie)
	return err
}

func (s *Service) receive(ctx context.Context, id int64, dest string, params url.Values, items []Item) error {
	cookie, err := s.Cookies.Get(ctx, id)
	if err != nil || cookie == "" {
		return errors.New("请先使用 share login 配置 115 Cookie")
	}
	if err := s.checkCookie(ctx, id, cookie); err != nil {
		return err
	}
	ids := make([]string, len(items))
	for i, item := range items {
		ids[i] = item.ID
	}
	params.Set("file_id", strings.Join(ids, ","))
	params.Set("cid", dest)
	params.Set("is_check", "0")
	if _, err := s.web(ctx, "/share/receive", params, cookie); err != nil {
		return fmt.Errorf("转存失败或未确认：%w", err)
	}
	s.Files.InvalidateDirectoryCaches(id)
	return nil
}
