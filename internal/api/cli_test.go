package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"litepan/internal/account"
	"litepan/internal/adminauth"
	"litepan/internal/builtin"
	"litepan/internal/domain"
)

func TestCLIRequiresAdminOverTCP(t *testing.T) {
	h := Handler{adminAuth: adminauth.New(nil, []byte("test"), nil)}
	req := httptest.NewRequest("POST", "http://localhost/api/cli", strings.NewReader(`{"command":"status","account":1}`))
	req.Header.Set("X-Forwarded-For", "127.0.0.1")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	h.cliHandler(&builtin.Service{})(res, req)
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("got %d", res.Code)
	}
	upReq := httptest.NewRequest("POST", "http://localhost/api/cli/upload", nil)
	upReq.Header.Set("X-Forwarded-For", "127.0.0.1")
	upRes := httptest.NewRecorder()
	h.cliUploadHandler()(upRes, upReq)
	if upRes.Code != http.StatusUnauthorized {
		t.Fatalf("upload over TCP got %d", upRes.Code)
	}
	tmdbReq := httptest.NewRequest("POST", "http://localhost/api/cli", strings.NewReader(`{"command":"tmdb login","account":1,"text":"tok"}`))
	tmdbReq.Header.Set("Content-Type", "application/json")
	tmdbRes := httptest.NewRecorder()
	h.cliHandler(&builtin.Service{})(tmdbRes, tmdbReq)
	if tmdbRes.Code != http.StatusUnauthorized {
		t.Fatalf("tmdb login over TCP got %d", tmdbRes.Code)
	}
	if !isLocalOnlyCLICommand("portal user add") || !isLocalOnlyCLICommand("gateway import") || isLocalOnlyCLICommand("status") {
		t.Fatal("unexpected isLocalOnlyCLICommand classification")
	}
}

func Test115AccountHidesAuthFields(t *testing.T) {
	a := &domain.Account{DriverType: "115_open", Config: `{"root_folder_id":"123"}`}
	v := account.View{Account: a, Config: `{"access_token":"token","refresh_token":"refresh","cookie":"secret"}`}
	if viewToDTO(v).Config != a.Config {
		t.Fatal("credentials returned")
	}
	a.Config = v.Config
	if strings.Contains(viewToDTO(v).Config, "token") {
		t.Fatal("legacy credential returned")
	}
}
