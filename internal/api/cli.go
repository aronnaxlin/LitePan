package api

import (
	"net"
	"net/http"

	"litepan/internal/builtin"
	"litepan/internal/domain"
)

func (h *Handler) cliHandler(s *builtin.Service) http.HandlerFunc {
	run := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var req builtin.Request
		r.Body = http.MaxBytesReader(w, r.Body, 128<<10)
		if r.Header.Get("Content-Type") != "application/json" || decodeJSON(r, &req) != nil {
			writeErr(w, domain.Errorf(domain.CodeValidation, "无效的 CLI 请求"))
			return
		}
		if _, local := r.Context().Value(http.LocalAddrContextKey).(*net.UnixAddr); !local && (req.Command == "share login" || req.Command == "share logout") {
			writeErr(w, domain.Errorf(domain.CodePermissionDenied, "分享凭据只能在服务端本机管理"))
			return
		}
		data, err := s.Execute(r.Context(), req)
		if err != nil {
			writeErr(w, domain.Errorf(domain.CodeValidation, "%s", err))
			return
		}
		writeOK(w, data)
	})
	remote := h.requireAdmin(run)
	return func(w http.ResponseWriter, r *http.Request) {
		// Trust only the owner-only Unix listener, never a header or a loopback address.
		if _, local := r.Context().Value(http.LocalAddrContextKey).(*net.UnixAddr); local {
			run(w, r)
			return
		}
		remote.ServeHTTP(w, r)
	}
}
