package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"
)

var (
	link      = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_./@-])(?:https?://)?(?:(?:www\.)?(?:115(?:cdn|pan|vod)?|anxia)\.com/s/|share\.115\.com/(?:s/)?)([a-z0-9]+)([/#?&a-z0-9_=.%+-]*)`)
	compact   = regexp.MustCompile(`(?i)(?:^|#)([a-z0-9]{5,64})-([a-z0-9]{4})(?:#|$)`)
	passParam = regexp.MustCompile(`(?i)[?&#](?:password|receive_code|pwd|code)=([a-z0-9]+)`)
	passLabel = regexp.MustCompile(`(?i)(?:提取码|访问码|接收码|取件码|密码|口令|(?:^|[^?&#a-z])(?:password|pwd))\s*[:=为是]?\s*([a-z0-9]+)`)
	validPass = regexp.MustCompile("^[a-zA-Z0-9]{4}$")
	numeric   = regexp.MustCompile("^[0-9]+$")
)

func parseShare(text, password string) (url.Values, error) {
	if decoded, err := url.PathUnescape(text); err == nil {
		text = decoded
	}
	text = norm.NFKC.String(html.UnescapeString(text))
	text = strings.Map(func(r rune) rune {
		if r == '\ufeff' || r >= '\u200b' && r <= '\u200d' {
			return -1
		}
		return r
	}, strings.TrimSpace(text))
	codes, passes := map[string]bool{}, map[string]bool{}
	for _, m := range link.FindAllStringSubmatch(text, -1) {
		if len(m[1]) < 5 || len(m[1]) > 64 || strings.HasPrefix(m[2], "-") || strings.HasPrefix(m[2], "_") {
			return nil, errors.New("无效的分享码")
		}
		codes[m[1]] = true
		for _, p := range passParam.FindAllStringSubmatch(m[2], -1) {
			passes[strings.ToLower(p[1])] = true
		}
	}
	for _, m := range compact.FindAllStringSubmatch(strings.Trim(text, "/"), -1) {
		codes[m[1]] = true
		passes[strings.ToLower(m[2])] = true
	}
	if len(codes) != 1 {
		return nil, errors.New("请一次提供一个 115 分享链接或 #分享码-提取码#")
	}
	for _, m := range passLabel.FindAllStringSubmatch(text, -1) {
		if validPass.MatchString(m[1]) {
			passes[strings.ToLower(m[1])] = true
		}
	}
	if password == "" {
		if len(passes) > 1 {
			return nil, errors.New("提取码冲突，请用 --password 指定")
		}
		for p := range passes {
			password = p
		}
	}
	if password != "" && !validPass.MatchString(password) {
		return nil, errors.New("提取码应为四位字母或数字")
	}
	var code string
	for c := range codes {
		code = c
	}
	return url.Values{"share_code": {code}, "receive_code": {password}}, nil
}

type Item struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	IsDir   bool   `json:"is_dir"`
	ModTime string `json:"mod_time"`
}

type webResponse struct {
	State bool
	Errno json.Number
	Data  json.RawMessage
}

// Fixed origin, no redirects, no cookie jar. Never forward raw HTTP errors containing a password.
func (s *Service) web(ctx context.Context, path string, params url.Values, cookie string) (json.RawMessage, error) {
	method, endpoint := http.MethodGet, "https://webapi.115.com"+path
	var body io.Reader
	if path == "/share/receive" {
		method = http.MethodPost
		body = strings.NewReader(params.Encode())
	} else if len(params) > 0 {
		endpoint += "?" + params.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, errors.New("无法构造 115 请求")
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	client := http.Client{Timeout: 30 * time.Second, Transport: s.transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err == nil {
		defer resp.Body.Close()
	}
	var result webResponse
	if err != nil || resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&result) != nil {
		if method == http.MethodPost {
			return nil, errors.New("转存结果未知，请先核对目标目录，勿直接重试")
		}
		return nil, errors.New("115 网页接口请求失败")
	}
	if !result.State {
		return nil, fmt.Errorf("115 拒绝请求（%s），请检查分享、提取码或网页登录状态", result.Errno)
	}
	return result.Data, nil
}

func (s *Service) listShare(ctx context.Context, params url.Values, cid string) ([]Item, error) {
	if !numeric.MatchString(cid) {
		return nil, errors.New("目录 ID 必须是数字")
	}
	q := url.Values{"cid": {cid}, "limit": {"100"}, "share_code": params["share_code"], "receive_code": params["receive_code"]}
	items := []Item{}
	seen := map[string]bool{}
	bad := errors.New("115 分享列表不完整或已变化，已停止")
	total := -1
	for {
		q.Set("offset", strconv.Itoa(len(items)))
		data, err := s.web(ctx, "/share/snap", q, "")
		if err != nil {
			return nil, err
		}
		var page struct {
			Count json.Number
			List  []struct {
				FID, CID, FC, S json.Number
				N               string
			}
		}
		if json.Unmarshal(data, &page) != nil || page.List == nil {
			return nil, bad
		}
		count, err := strconv.Atoi(page.Count.String())
		if err != nil || count < 0 || (total >= 0 && total != count) {
			return nil, bad
		}
		total = count
		for _, row := range page.List {
			dir := row.FC == "0"
			id := row.FID.String()
			if dir {
				id = row.CID.String()
			}
			if (!dir && row.FC != "1") || !numeric.MatchString(id) || id == "0" || seen[id] || row.N == "" {
				return nil, bad
			}
			seen[id] = true
			var size int64
			if row.S != "" {
				size, err = row.S.Int64()
				if err != nil || size < 0 {
					return nil, bad
				}
			}
			items = append(items, Item{ID: id, Name: row.N, IsDir: dir, Size: size})
		}
		if len(items) == total {
			return items, nil
		}
		if len(items) > total || len(page.List) == 0 {
			return nil, bad
		}
	}
}
