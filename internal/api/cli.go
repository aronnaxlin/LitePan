package api

import (
	"net"
	"net/http"

	"litepan/internal/builtin"
	"litepan/internal/domain"
)

func (h *Handler) cliAuthGate(next http.HandlerFunc) http.HandlerFunc {
	remote := h.requireAdmin(next)
	return func(w http.ResponseWriter, r *http.Request) {
		// Trust only the owner-only Unix listener, never a header or a loopback address.
		if _, local := r.Context().Value(http.LocalAddrContextKey).(*net.UnixAddr); local {
			next(w, r)
			return
		}
		remote.ServeHTTP(w, r)
	}
}

func (h *Handler) cliHandler(s *builtin.Service) http.HandlerFunc {
	return h.cliAuthGate(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var req builtin.Request
		r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
		if r.Header.Get("Content-Type") != "application/json" || decodeJSON(r, &req) != nil {
			writeErr(w, domain.Errorf(domain.CodeValidation, "无效的 CLI 请求"))
			return
		}
		if _, local := r.Context().Value(http.LocalAddrContextKey).(*net.UnixAddr); !local && isLocalOnlyCLICommand(req.Command) {
			writeErr(w, domain.Errorf(domain.CodePermissionDenied, "敏感凭据与网关管理只能在服务端本机执行"))
			return
		}
		data, err := s.Execute(r.Context(), req)
		if err != nil {
			writeErr(w, domain.Errorf(domain.CodeValidation, "%s", err))
			return
		}
		writeOK(w, data)
	})
}

func isLocalOnlyCLICommand(cmd string) bool {
	switch cmd {
	case "share login", "share logout", "tmdb login",
		"gateway import", "portal user list", "portal user add", "portal user del":
		return true
	default:
		return false
	}
}

func (h *Handler) cliUploadHandler() http.HandlerFunc {
	return h.cliAuthGate(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if h.uploads == nil {
			writeErr(w, domain.Errf(domain.CodeNotImplement))
			return
		}
		h.createUploadTask(w, r)
	})
}
