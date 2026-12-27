package builtin

import (
	"context"
	"errors"
	"strings"

	"litepan/internal/embyproxy"
)

type embyConfigParams struct {
	ConfigID string `json:"config_id,omitempty"`
}

func (s *Service) embyLibraries(ctx context.Context, r Request) (any, error) {
	if s.EmbyProxy == nil {
		return nil, errors.New("Emby 服务未就绪")
	}
	var p embyConfigParams
	_ = decodeParams(r.Params, &p)
	libs, err := s.EmbyProxy.ListLibraries(ctx, strings.TrimSpace(p.ConfigID))
	if err != nil {
		return nil, err
	}
	return map[string]any{"count": len(libs), "libraries": libs}, nil
}

type embyRefreshParams struct {
	LibraryID string `json:"library_id,omitempty"`
	Mode      string `json:"mode,omitempty"`
	ConfigID  string `json:"config_id,omitempty"`
}

func (s *Service) embyRefresh(ctx context.Context, r Request) (any, error) {
	if s.EmbyProxy == nil {
		return nil, errors.New("Emby 服务未就绪")
	}
	var p embyRefreshParams
	_ = decodeParams(r.Params, &p)
	req, err := buildEmbyRefreshRequest(p.LibraryID, p.Mode, p.ConfigID)
	if err != nil {
		return nil, err
	}
	res, err := s.EmbyProxy.RefreshLibrary(ctx, req)
	if err != nil {
		return nil, err
	}
	libDisplay := req.LibraryID
	if libDisplay == "" {
		libDisplay = "(全部)"
	}
	return map[string]any{
		"success":    true,
		"library_id": libDisplay,
		"data":       res,
	}, nil
}

func buildEmbyRefreshRequest(libraryID, mode, configID string) (embyproxy.RefreshRequest, error) {
	libraryID = strings.TrimSpace(libraryID)
	mode = strings.TrimSpace(mode)
	configID = strings.TrimSpace(configID)
	if libraryID != "" {
		if mode != "" && mode != "library" {
			return embyproxy.RefreshRequest{}, errors.New("--library 只能与 --mode library 同用")
		}
		// v1.0.0 requires mode=library when targeting a single library; empty mode triggers global refresh.
		mode = "library"
	}
	return embyproxy.RefreshRequest{
		ConfigID:  configID,
		Mode:      mode,
		LibraryID: libraryID,
	}, nil
}

func (s *Service) embyTest(ctx context.Context, _ Request) (any, error) {
	if s.EmbyProxy == nil {
		return nil, errors.New("Emby 服务未就绪")
	}
	if err := s.EmbyProxy.Test(ctx); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

func (s *Service) embyConfig(_ context.Context, _ Request) (any, error) {
	if s.EmbyProxy == nil {
		return nil, errors.New("Emby 服务未就绪")
	}
	return s.EmbyProxy.State(nil), nil
}
