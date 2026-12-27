package builtin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"litepan/internal/buildinfo"
)

const usage = `litepan [serve] [--listen :5211] [--data-dir PATH] [--strm-dir PATH]
litepan status
litepan ls [PATH] [--refresh]
litepan share ls TEXT|- [--password CODE] [--cid ID]
litepan share save TEXT|- --to /目录 [--password CODE] [--commit]
litepan share login      从管道读取 Cookie，只能在服务端本机执行
litepan share logout     清除服务端保存的分享 Cookie
通用选项  --account ID（默认 1） --json  --host https://...（默认使用本机 Unix Socket）
分享文本可通过 - 从标准输入读取。转存默认仅预演。
`

func parse(args []string) (Request, string, error) {
	host := os.Getenv("LITEPAN_HOST")
	account := os.Getenv("LITEPAN_ACCOUNT_ID")
	if account == "" {
		account = "1"
	}
	var r Request
	var words []string
	invalid := errors.New("参数不正确，请查看 litepan --help")
	for i := 0; i < len(args); i++ {
		switch a := args[i]; a {
		case "--json":
		case "--commit":
			r.Commit = true
		case "--refresh":
			r.Refresh = true
		case "--account", "--host", "--to", "--cid", "--password", "-p":
			i++
			if i >= len(args) || args[i] == "" || strings.HasPrefix(args[i], "-") {
				return r, "", invalid
			}
			switch a {
			case "--account":
				account = args[i]
			case "--host":
				host = args[i]
			case "--to":
				r.To = args[i]
			case "--cid":
				r.CID = args[i]
			default:
				r.Password = args[i]
			}
		default:
			if a != "-" && strings.HasPrefix(a, "-") {
				return r, "", invalid
			}
			words = append(words, a)
		}
	}
	n, err := strconv.ParseInt(account, 10, 64)
	if err != nil || n < 1 || len(words) == 0 {
		return r, "", invalid
	}
	r.Account = n
	r.Command, words = words[0], words[1:]
	if r.Command == "share" && len(words) > 0 {
		r.Command += " " + words[0]
		words = words[1:]
	}
	if r.Command != "share save" && (r.Commit || r.To != "") {
		return r, "", invalid
	}
	if (r.Command != "ls" && r.Refresh) || (r.Command != "share ls" && r.CID != "") {
		return r, "", invalid
	}
	if r.Password != "" && r.Command != "share save" && r.Command != "share ls" {
		return r, "", invalid
	}
	switch r.Command {
	case "status", "share login", "share logout":
		if len(words) != 0 {
			return r, "", invalid
		}
	case "ls":
		if len(words) > 1 {
			return r, "", invalid
		}
		r.Text = "/"
		if len(words) == 1 {
			r.Text = words[0]
		}
	case "share ls", "share save":
		if len(words) != 1 || r.Command == "share save" && r.To == "" {
			return r, "", invalid
		}
		r.Text = words[0]
	default:
		return r, "", invalid
	}
	return r, host, nil
}

func socketPath(dataDir string) string { return filepath.Join(dataDir, ".cli", "litepan.sock") }

func call(dir, host string, r Request) (json.RawMessage, error) {
	base := "http://litepan"
	transport := &http.Transport{}
	if host == "" {
		if err := privateDir(filepath.Dir(socketPath(dir))); err != nil {
			return nil, err
		}
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socketPath(dir))
		}
	} else {
		u, err := url.Parse(host)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, errors.New("远程地址需要 HTTPS，本机请使用默认 Unix Socket")
		}
		base = strings.TrimRight(host, "/")
	}
	b, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest("POST", base+"/api/cli", bytes.NewReader(b))
	if err != nil {
		return nil, errors.New("服务地址无效")
	}
	req.Header.Set("Content-Type", "application/json")
	if host != "" {
		session := os.Getenv("LITEPAN_COOKIE")
		if session == "" {
			return nil, errors.New("远程访问需要 LITEPAN_COOKIE 管理员会话")
		}
		req.AddCookie(&http.Cookie{Name: "admin_session", Value: session})
	}
	client := http.Client{Transport: transport, Timeout: 2 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	var result struct {
		Success bool
		Data    json.RawMessage
		Message string
	}
	if err == nil {
		defer resp.Body.Close()
	}
	if err != nil || json.NewDecoder(resp.Body).Decode(&result) != nil {
		if r.Commit {
			return nil, errors.New("转存结果未知，请先检查目标目录")
		}
		return nil, errors.New("无法连接内置 CLI，请确认服务运行中并使用相同的数据目录")
	}
	if !result.Success || resp.StatusCode != 200 {
		if result.Message == "" {
			return nil, errors.New("LitePan 请求失败")
		}
		return nil, errors.New(result.Message)
	}
	return result.Data, nil
}

func Run(dir string, args []string) int {
	if slices.Contains(args, "--help") || slices.Contains(args, "-h") {
		fmt.Print(usage)
		return 0
	}
	if slices.Contains(args, "--version") || slices.Contains(args, "-V") {
		fmt.Println("litepan", buildinfo.Version)
		return 0
	}
	jsonMode := slices.Contains(args, "--json")
	fail := func(err error) int {
		if jsonMode {
			_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"success": false, "error": err.Error()})
		} else {
			fmt.Fprintln(os.Stderr, err)
		}
		return 1
	}
	r, host, err := parse(args)
	if err != nil {
		return fail(err)
	}
	if host != "" && (r.Command == "share login" || r.Command == "share logout") {
		return fail(errors.New("请在服务端本机管理分享凭据，并取消 LITEPAN_HOST"))
	}
	if r.Command == "share login" || r.Text == "-" && strings.HasPrefix(r.Command, "share ") {
		if r.Command == "share login" {
			if info, err := os.Stdin.Stat(); err != nil || info.Mode()&os.ModeCharDevice != 0 {
				return fail(errors.New("请用管道传入 Cookie，避免终端回显"))
			}
		}
		b, err := io.ReadAll(io.LimitReader(os.Stdin, 65537))
		if err != nil || len(b) > 65536 {
			return fail(errors.New("标准输入读取失败或超过 64 KiB"))
		}
		r.Text = strings.TrimSpace(string(b))
	}
	data, err := call(dir, host, r)
	if err != nil {
		return fail(err)
	}
	if jsonMode {
		fmt.Println(string(data))
		return 0
	}
	var list struct {
		Items       []Item
		Destination string
		Committed   bool
	}
	if json.Unmarshal(data, &list) == nil && list.Items != nil {
		if list.Destination != "" {
			action := "预演，未写入"
			if list.Committed {
				action = "115 已受理"
			}
			fmt.Printf("%s → %q\n", action, list.Destination)
		}
		for _, item := range list.Items {
			if item.IsDir {
				item.Name += "/"
			}
			fmt.Printf("[%s] %q  %d B\n", item.ID, item.Name, item.Size)
		}
	} else {
		fmt.Println(string(data))
	}
	return 0
}
