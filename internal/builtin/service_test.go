package builtin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
	"testing"

	"litepan/internal/domain"
	"litepan/internal/store"
)

func TestParseShare(t *testing.T) {
	for _, s := range []string{
		"https://115cdn.com/s/abc123456?password=a123#",
		"【分享】https://115.com/s/abc123456\n提取码：a123。",
		"密码为 a123，https://share.115.com/abc123456",
		"https://www.anxia.com/s/abc123456?from=copy&amp;receive_code=a123",
		"115pan.com/s/abc123456#pwd=a123",
		"https://115vod.com/s/abc123456?code=a123",
		"复制 #abc123456-a123# 打开 115",
		"/abc123456-a123/",
		"链接：https%3A%2F%2F115.com%2Fs%2Fabc123456 访问码：ａ１２３",
		"https://115\u200bcdn.com/s/abc123456，口令 a123",
	} {
		p, err := parseShare(s, "")
		if err != nil || p.Get("share_code") != "abc123456" || p.Get("receive_code") != "a123" {
			t.Errorf("parse %q: %v %v", s, p, err)
		}
	}
	for _, s := range []string{"https://evil115.com/s/abc123456", "https://x.115.com/s/abc123456", "https://example.org/115.com/s/abc123456", "https://115.com/s/abc123456?password=12345", "https://115.com/s/abc123456 https://115.com/s/abc123457", "https://115.com/s/abc123456 #abc123457-a123#", "口令", "https://115.com/s/abc123456?password=a123 密码 3333"} {
		if _, err := parseShare(s, ""); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
	p, err := parseShare("https://115.com/s/abc123456?password=a123 密码 3333", "4444")
	if err != nil || p.Get("receive_code") != "4444" {
		t.Fatal("override failed")
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (fn roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestShare(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, store.Options{Memory: true})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	repos := store.New(db)
	id, err := repos.Accounts.Create(ctx, &domain.Account{Name: "test", DriverType: "115_open", IsActive: true, Config: `{"root_folder_id":"877"}`})
	if err != nil {
		t.Fatal(err)
	}
	vault, err := store.NewShareCookies(db, []byte("test-secret"))
	if err != nil {
		t.Fatal(err)
	}
	const cookie = "UID=42_test; CID=mock; SEID=private"
	uid := "42"
	service := Service{Store: repos, Cookies: vault, Profile: func(context.Context, int64) (*domain.AccountProfile, error) {
		return &domain.AccountProfile{UserID: uid}, nil
	}}
	posts := 0
	duplicate := false
	service.transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "webapi.115.com" || r.URL.Scheme != "https" {
			t.Fatal("unexpected origin")
		}
		if r.URL.Path != "/share/snap" && r.Header.Get("Cookie") != cookie {
			t.Fatal("missing cookie")
		}
		body := `{"state":true}`
		switch r.URL.Path {
		case "/user/setting":
		case "/share/snap":
			if r.Header.Get("Cookie") != "" {
				t.Fatal("cookie on anonymous request")
			}
			body = `{"state":true,"data":{"count":"2","list":[{"fc":0,"cid":"3591779023140685303","n":"folder"}]}}`
			if !duplicate && r.URL.Query().Get("offset") == "1" {
				body = `{"state":true,"data":{"count":2,"list":[{"fc":"1","fid":3591779023140685304,"n":"episode","s":"987"}]}}`
			}
		case "/share/receive":
			posts++
			if r.Method != "POST" || r.FormValue("file_id") != "3591779023140685303,3591779023140685304" || r.FormValue("cid") != "877" || r.FormValue("receive_code") != "a123" || r.FormValue("share_code") != "abc123456" {
				t.Fatal("incorrect receive request")
			}
		default:
			t.Fatal("unexpected endpoint")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	run := func(req Request, wantErr bool) {
		t.Helper()
		req.Account = id
		data, err := service.Execute(ctx, req)
		if (err != nil) != wantErr {
			t.Fatalf("%s error %v", req.Command, err)
		}
		encoded, _ := json.Marshal(data)
		if strings.Contains(string(encoded), "private") || strings.Contains(string(encoded), "a123") {
			t.Fatal("secret in response")
		}
	}
	save := Request{Command: "share save", Text: "#abc123456-a123#", To: "/"}
	run(save, false)
	save.Commit = true
	run(save, true)
	run(Request{Command: "share login", Text: cookie}, false)
	run(Request{Command: "status"}, false)
	if err := repos.AuthStates.Upsert(ctx, &domain.AuthState{AccountID: id, AccessToken: "test"}); err != nil {
		t.Fatal(err)
	}
	uid = "43"
	run(save, true)
	uid = "42"
	duplicate = true
	run(save, true)
	duplicate = false
	if posts != 0 {
		t.Fatal("unexpected transfer")
	}
	run(save, false)
	run(Request{Command: "share logout"}, false)
	run(save, true)
	if posts != 1 {
		t.Fatalf("got %d transfers", posts)
	}
	run(Request{Command: "share login", Text: cookie}, false)
	if err := repos.Accounts.Delete(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got, err := vault.Get(ctx, id); err != nil || got != "" {
		t.Fatal("deleted account kept cookie")
	}
}

func TestSocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix socket permissions")
	}
	dir := t.TempDir()
	ln, err := Listen(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if f, err := os.Stat(socketPath(dir)); err != nil || f.Mode().Perm() != 0600 {
		t.Fatal("unexpected socket permissions")
	}
	if other, err := Listen(dir); err == nil {
		other.Close()
		t.Fatal("took over active listener")
	}
}

func TestWebRefusesRedirectAndMalformedReply(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
	}{
		{302, ""}, {200, "not JSON"}, {200, `{"state":false,"error":"private","errno":99}`},
	} {
		calls := 0
		s := Service{transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: tc.status, Header: http.Header{"Location": {"https://example.invalid/"}}, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		})}
		_, err := s.web(t.Context(), "/share/receive", nil, "UID=private")
		if calls != 1 || err == nil || strings.Contains(err.Error(), "private") {
			t.Fatalf("unsafe transfer response: %d %v", calls, err)
		}
	}
}

func TestParseCommand(t *testing.T) {
	t.Setenv("LITEPAN_ACCOUNT_ID", "1")
	r, _, err := parse([]string{"--json", "share", "save", "-", "--to", "/Incoming", "--account", "8", "-p", "a123"})
	if err != nil || r.Commit || r.Account != 8 || r.Text != "-" || r.Password != "a123" {
		t.Fatal("wrong dry run")
	}
	for _, cmd := range []string{"share save - --commit", "share login secret", "share ls - --commit", "share save - --cid 1 --to /", "ls / --to /", "status --account 0"} {
		if _, _, err := parse(strings.Fields(cmd)); err == nil {
			t.Error("accepted", cmd)
		}
	}
}
