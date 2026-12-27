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

	"litepan/internal/buildinfo"
	"litepan/internal/domain"
	"litepan/internal/file"
	"litepan/internal/store"
)

type Request struct {
	Command  string `json:"command"`
	Account  int64  `json:"account"`
	Text     string `json:"text,omitempty"`
	Password string `json:"password,omitempty"`
	CID      string `json:"cid,omitempty"`
	To       string `json:"to,omitempty"`
	Commit   bool   `json:"commit,omitempty"`
	Refresh  bool   `json:"refresh,omitempty"`
}

type Service struct {
	Store     *store.Store
	Files     *file.Service
	Profile   func(context.Context, int64) (*domain.AccountProfile, error)
	Cookies   *store.ShareCookies
	transport http.RoundTripper
}

func (s *Service) Execute(ctx context.Context, r Request) (any, error) {
	if r.Account <= 0 {
		return nil, errors.New("账号 ID 必须是正整数")
	}
	if r.Commit && r.Command != "share save" {
		return nil, errors.New("只有 share save 可以使用 --commit")
	}
	switch r.Command {
	case "share ls", "share save":
		return s.share(ctx, r)
	case "status":
		return s.status(ctx, r)
	case "ls":
		return s.list(ctx, r)
	case "share login", "share logout":
		return s.credentials(ctx, r)
	default:
		return nil, errors.New("未知命令")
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
	cookie, err := s.Cookies.Get(ctx, r.Account)
	if err != nil {
		return nil, errors.New("无法解密分享凭据，请检查 LitePan 密钥")
	}
	info["share_cookie_configured"] = cookie != ""
	return info, nil
}

func (s *Service) list(ctx context.Context, r Request) (any, error) {
	acc, err := s.Store.Accounts.Get(ctx, r.Account)
	if err != nil || !acc.IsActive {
		return nil, errors.New("账号不存在或已禁用")
	}
	id, err := s.directory(ctx, acc, r.Text, r.Refresh)
	if err != nil {
		return nil, err
	}
	entries, err := s.Files.List(ctx, r.Account, id, r.Refresh)
	if err != nil {
		return nil, errors.New("无法读取目录，请检查账号授权和路径")
	}
	items := make([]Item, 0, len(entries))
	for _, e := range entries {
		item := Item{ID: e.ID, Name: e.Name, Size: e.Size, IsDir: e.IsDir}
		if !e.ModTime.IsZero() {
			item.ModTime = e.ModTime.Format("2006-01-02T15:04:05Z07:00")
		}
		items = append(items, item)
	}
	return map[string]any{"path": r.Text, "parent_id": id, "count": len(items), "items": items}, nil
}

func (s *Service) credentials(ctx context.Context, r Request) (any, error) {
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
	var cfg struct {
		Root string `json:"root_folder_id"`
	}
	if acc.DriverType == "115_open" && acc.Config != "" && json.Unmarshal([]byte(acc.Config), &cfg) != nil {
		return "", errors.New("账号根目录配置无效")
	}
	if cfg.Root == "" && acc.DriverType == "115_open" {
		cfg.Root = "0"
	}
	id, err := s.Files.DirectoryID(ctx, acc.ID, cfg.Root, path, refresh)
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
