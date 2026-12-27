package builtin

import (
	"context"
	"errors"
	"math"
	"time"
)

func (s *Service) cacheList(ctx context.Context, _ Request) (any, error) {
	if s.CacheRetention == nil {
		return nil, errors.New("缓存保持服务未就绪")
	}
	tasks, err := s.CacheRetention.ListTasks(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]map[string]any, 0, len(tasks))
	for _, t := range tasks {
		row := map[string]any{
			"id":                  t.ID,
			"account_id":          t.AccountID,
			"account_name":        t.AccountName,
			"parent_id":           t.ParentID,
			"path":                t.Path,
			"scan_depth":          t.ScanDepth,
			"api_interval":        t.ApiInterval,
			"refresh_interval":    t.RefreshInterval,
			"status":              t.Status,
			"paused_reason":       t.PausedReason,
			"file_count":          t.FileCount,
			"last_refresh_status": t.LastRefreshStatus,
			"last_duration_ms":    t.LastDurationMS,
			"last_api_calls":      t.LastAPICalls,
			"last_skip_calls":     t.LastSkipCalls,
			"last_scanned_dirs":   t.LastScannedDirs,
			"error_message":       t.ErrorMessage,
			"is_running":          s.CacheRetention.IsExecuting(t.ID),
			"is_pending":          s.CacheRetention.IsPending(t.ID),
		}
		if t.LastRefresh != nil {
			row["last_refresh"] = t.LastRefresh.Format(time.RFC3339)
		}
		items = append(items, row)
	}
	return map[string]any{"count": len(items), "configs": items}, nil
}

type cacheIDParams struct {
	ConfigID int64 `json:"config_id"`
}

func (s *Service) cacheRefresh(ctx context.Context, r Request) (any, error) {
	if s.CacheRetention == nil {
		return nil, errors.New("缓存保持服务未就绪")
	}
	var p cacheIDParams
	if err := decodeParams(r.Params, &p); err != nil || p.ConfigID <= 0 {
		return nil, errors.New("请提供有效的缓存任务 ID")
	}
	res := s.CacheRetention.RunNow(ctx, p.ConfigID)
	out := map[string]any{
		"success":             res.State != "too_soon" && res.State != "cache_disabled",
		"config_id":           p.ConfigID,
		"state":               res.State,
		"message":             res.Message(),
		"too_soon":            res.State == "too_soon",
		"retry_after_seconds": res.RetryAfterSeconds,
		"startup_remaining":   res.StartupRemaining,
		"cache_ttl_minutes":   res.CacheTTLMinutes,
	}
	if res.State == "cache_disabled" {
		return nil, errors.New(res.Message())
	}
	return out, nil
}

func (s *Service) cacheStop(ctx context.Context, r Request) (any, error) {
	if s.CacheRetention == nil {
		return nil, errors.New("缓存保持服务未就绪")
	}
	var p cacheIDParams
	if err := decodeParams(r.Params, &p); err != nil || p.ConfigID <= 0 {
		return nil, errors.New("请提供有效的缓存任务 ID")
	}
	if err := s.CacheRetention.ForceStop(ctx, p.ConfigID); err != nil {
		return nil, err
	}
	return map[string]any{"success": true, "config_id": p.ConfigID}, nil
}

func (s *Service) cacheStats(ctx context.Context, _ Request) (any, error) {
	out := map[string]any{}
	if s.CacheRetention != nil {
		if st, err := s.CacheRetention.Stats(ctx); err == nil {
			out["retention"] = st
		} else {
			out["retention_error"] = err.Error()
		}
	}
	if s.Cache != nil {
		st := s.Cache.Stats()
		hitRate := 0.0
		if s.ListHits != nil {
			hitRate = math.Round(s.ListHits.HitRate()*10) / 10
		}
		out["cache"] = map[string]any{
			"total_keys":       st.Items,
			"total_size_bytes": st.Bytes,
			"hits":             st.Hits,
			"misses":           st.Misses,
			"evictions":        st.Evictions,
			"expirations":      st.Expirations,
			"hit_rate":         hitRate,
		}
	}
	return out, nil
}

func (s *Service) cacheClear(_ context.Context, _ Request) (any, error) {
	if s.Cache == nil {
		return nil, errors.New("缓存服务未就绪")
	}
	cleared := s.Cache.ClearAll()
	if s.ListHits != nil {
		s.ListHits.Reset()
	}
	if s.Playback != nil {
		s.Playback.InvalidateAll()
	}
	return map[string]any{"success": true, "cleared_count": cleared}, nil
}
