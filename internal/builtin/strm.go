package builtin

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"litepan/internal/domain"
	"litepan/internal/settings"
	"litepan/internal/strm"
	"litepan/internal/strmscrape"
)

func (s *Service) strmList(ctx context.Context, _ Request) (any, error) {
	if s.Strm == nil {
		return nil, errors.New("STRM 服务未就绪")
	}
	tasks, err := s.Strm.ListTasks(ctx)
	if err != nil {
		return nil, err
	}
	managedIDs := map[int64]struct{}{}
	if s.Automation != nil {
		if m, merr := s.Automation.ManagedStrmTaskIDs(ctx); merr == nil {
			managedIDs = m
		}
	}
	out := make([]map[string]any, 0, len(tasks))
	for _, t := range tasks {
		meta := s.Strm.TaskListMeta(t.ID, t.Status)
		_, managed := managedIDs[t.ID]
		row := map[string]any{
			"id":                  t.ID,
			"name":                t.Name,
			"account_id":          t.AccountID,
			"parent_id":           t.ParentID,
			"path":                t.Path,
			"recursive":           t.Recursive,
			"scan_mode":           t.ScanMode,
			"output_folder":       t.OutputFolder,
			"group_dir":           t.GroupDir,
			"status":              t.Status,
			"paused_reason":       t.PausedReason,
			"error_message":       t.ErrorMessage,
			"scanned_count":       t.ScannedCount,
			"generated_count":     t.GeneratedCount,
			"updated_count":       t.UpdatedCount,
			"removed_count":       t.RemovedCount,
			"last_scan_status":    t.LastScanStatus,
			"automation_managed":  managed,
			"is_scanning":         meta.IsScanning,
			"scan_phase":          meta.Phase,
			"current_label":       meta.CurrentLabel,
			"scanned_dirs":        meta.ScannedDirs,
			"scanned_files":       meta.ScannedFiles,
			"current_duration_ms": meta.CurrentDurationMs,
		}
		if !t.LastScan.IsZero() {
			row["last_scan"] = t.LastScan.Format(time.RFC3339)
		}
		out = append(out, row)
	}
	return map[string]any{"count": len(out), "tasks": out}, nil
}

type strmTaskParams struct {
	TaskID int64  `json:"task_id"`
	Mode   string `json:"mode,omitempty"`
}

func (s *Service) strmRun(ctx context.Context, r Request) (any, error) {
	if s.Strm == nil {
		return nil, errors.New("STRM 服务未就绪")
	}
	var p strmTaskParams
	if err := decodeParams(r.Params, &p); err != nil || p.TaskID <= 0 {
		return nil, errors.New("请提供有效的 STRM 任务 ID")
	}
	mode := strings.TrimSpace(p.Mode)
	if mode == "" {
		mode = domain.StrmRunModeAuto
	}
	task, err := s.Strm.RunTaskNow(ctx, p.TaskID, mode, domain.StrmRunManual)
	if err != nil {
		if strings.Contains(err.Error(), "缓存") {
			return nil, fmt.Errorf("%s。STRM 与同账号的缓存保持任务互斥，等缓存任务跑完再试", err)
		}
		return nil, err
	}
	return map[string]any{"success": true, "task_id": task.ID, "name": task.Name, "mode": mode}, nil
}

func (s *Service) strmStop(ctx context.Context, r Request) (any, error) {
	if s.Strm == nil {
		return nil, errors.New("STRM 服务未就绪")
	}
	var p strmTaskParams
	if err := decodeParams(r.Params, &p); err != nil || p.TaskID <= 0 {
		return nil, errors.New("请提供有效的 STRM 任务 ID")
	}
	stopped, err := s.Strm.ForceStopTask(ctx, p.TaskID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"success": true, "task_id": p.TaskID, "stopped": stopped}, nil
}

func (s *Service) strmToggle(ctx context.Context, r Request) (any, error) {
	if s.Strm == nil {
		return nil, errors.New("STRM 服务未就绪")
	}
	var p strmTaskParams
	if err := decodeParams(r.Params, &p); err != nil || p.TaskID <= 0 {
		return nil, errors.New("请提供有效的 STRM 任务 ID")
	}
	task, err := s.Strm.ToggleTask(ctx, p.TaskID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"success": true, "task_id": task.ID, "status": task.Status}, nil
}

type strmSettingsParams struct {
	BaseURL string `json:"base_url,omitempty"`
}

func (s *Service) strmSettings(ctx context.Context, r Request) (any, error) {
	if s.Strm == nil {
		return nil, errors.New("STRM 服务未就绪")
	}
	var p strmSettingsParams
	_ = decodeParams(r.Params, &p)
	if strings.TrimSpace(p.BaseURL) != "" {
		if err := s.Strm.UpdateRuntimeSettings(ctx, map[string]string{
			settings.KeyStrmBaseURL: strings.TrimSpace(p.BaseURL),
		}); err != nil {
			return nil, err
		}
	}
	data, err := s.Strm.GetRuntimeSettings(ctx, "")
	if err != nil {
		return nil, err
	}
	return redactSecrets(data), nil
}

type strmDirParams struct {
	Path string `json:"path"`
}

func (s *Service) strmDirEntries(ctx context.Context, accountID int64, rawPath string) (*Resolved, []strm.CurrentDirectoryEntry, error) {
	acc, err := s.activeAccount(ctx, accountID)
	if err != nil {
		return nil, nil, err
	}
	res, err := s.resolvePath(ctx, acc, rawPath, true)
	if err != nil {
		return nil, nil, err
	}
	if !res.IsDir {
		return nil, nil, fmt.Errorf("目标不是目录：%s", res.Path)
	}
	items, err := s.Files.List(ctx, accountID, res.ID, true)
	if err != nil {
		return nil, nil, err
	}
	return res, toCurrentDirEntries(items), nil
}

func toCurrentDirEntries(items []domain.FileItem) []strm.CurrentDirectoryEntry {
	out := make([]strm.CurrentDirectoryEntry, 0, len(items))
	for _, it := range items {
		out = append(out, strm.CurrentDirectoryEntry{
			ID:    it.ID,
			Name:  it.Name,
			Size:  it.Size,
			IsDir: it.IsDir,
		})
	}
	return out
}

func (s *Service) strmDirStatus(ctx context.Context, r Request) (any, error) {
	if s.Strm == nil {
		return nil, errors.New("STRM 服务未就绪")
	}
	var p strmDirParams
	if err := decodeParams(r.Params, &p); err != nil || strings.TrimSpace(p.Path) == "" {
		return nil, errors.New("请提供目录路径")
	}
	res, entries, err := s.strmDirEntries(ctx, r.Account, p.Path)
	if err != nil {
		return nil, err
	}
	status, err := s.Strm.CheckCurrentDirectoryStatus(ctx, r.Account, res.ID, res.Path, pathSegments(res.Path), entries)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"path":             res.Path,
		"matched_task_id":  status.MatchedTaskID,
		"pending_strm":     status.PendingStrm,
		"pending_metadata": status.PendingMetadata,
	}, nil
}

func (s *Service) strmGenerateHere(ctx context.Context, r Request) (any, error) {
	if s.Strm == nil {
		return nil, errors.New("STRM 服务未就绪")
	}
	var p strmDirParams
	if err := decodeParams(r.Params, &p); err != nil || strings.TrimSpace(p.Path) == "" {
		return nil, errors.New("请提供目录路径")
	}
	res, entries, err := s.strmDirEntries(ctx, r.Account, p.Path)
	if err != nil {
		return nil, err
	}
	result, err := s.Strm.GenerateCurrentDirectory(ctx, r.Account, res.ID, res.Path, pathSegments(res.Path), entries)
	if err != nil {
		return nil, err
	}
	if result.MatchedTaskID == 0 {
		return nil, fmt.Errorf("目录不在任何 STRM 任务范围内：%s", res.Path)
	}
	return map[string]any{
		"success": true,
		"path":    res.Path,
		"data": map[string]any{
			"matched_task_id":       result.MatchedTaskID,
			"created":               result.Created,
			"updated":               result.Updated,
			"skipped_existing":      result.SkippedExisting,
			"skipped_conflict":      result.SkippedConflict,
			"skipped_path_too_long": result.SkippedPathTooLong,
			"deleted":               result.Deleted,
			"media_count":           result.MediaCount,
			"metadata_created":      result.MetadataCreated,
			"metadata_uploaded":     result.MetadataUploaded,
			"metadata_deleted":      result.MetadataDeleted,
		},
	}, nil
}

// ---------- STRM Scrape Commands ----------

type scrapeRunParams struct {
	StrmTaskID int64  `json:"strm_task_id"`
	WriteMode  string `json:"write_mode,omitempty"`
}

func (s *Service) strmScrapeRun(ctx context.Context, r Request) (any, error) {
	if s.StrmScrape == nil {
		return nil, errors.New("STRM 刮削服务未就绪")
	}
	var p scrapeRunParams
	if err := decodeParams(r.Params, &p); err != nil || p.StrmTaskID <= 0 {
		return nil, errors.New("--task 必须是正整数")
	}
	if err := s.StrmScrape.RunAsync(ctx, strmscrape.RunRequest{
		StrmTaskID: p.StrmTaskID,
		WriteMode:  p.WriteMode,
	}); err != nil {
		return nil, err
	}
	return map[string]any{"success": true, "progress": s.StrmScrape.GetProgress()}, nil
}

func (s *Service) strmScrapeStop(_ context.Context, _ Request) (any, error) {
	if s.StrmScrape == nil {
		return nil, errors.New("STRM 刮削服务未就绪")
	}
	s.StrmScrape.Stop()
	return map[string]any{"success": true, "progress": s.StrmScrape.GetProgress()}, nil
}

func (s *Service) strmScrapeProgress(_ context.Context, _ Request) (any, error) {
	if s.StrmScrape == nil {
		return nil, errors.New("STRM 刮削服务未就绪")
	}
	return s.StrmScrape.GetProgress(), nil
}

type scrapeItemsParams struct {
	StrmTaskID int64  `json:"strm_task_id"`
	Status     string `json:"status,omitempty"`
	Keyword    string `json:"keyword,omitempty"`
	MediaType  string `json:"media_type,omitempty"`
	Limit      int    `json:"limit,omitempty"`
	Offset     int    `json:"offset,omitempty"`
}

func (s *Service) strmScrapeItems(ctx context.Context, r Request) (any, error) {
	if s.StrmScrape == nil {
		return nil, errors.New("STRM 刮削服务未就绪")
	}
	var p scrapeItemsParams
	if err := decodeParams(r.Params, &p); err != nil || p.StrmTaskID <= 0 {
		return nil, errors.New("--task 必须是正整数")
	}
	if p.Limit <= 0 {
		p.Limit = 50
	}
	return s.StrmScrape.ListItems(ctx, p.StrmTaskID, strmscrape.ItemListQuery{
		Status:    p.Status,
		Keyword:   p.Keyword,
		MediaType: p.MediaType,
		Limit:     p.Limit,
		Offset:    p.Offset,
	})
}

type scrapeRematchParams struct {
	StrmTaskID int64  `json:"strm_task_id"`
	ItemID     string `json:"item_id"`
	TMDBID     string `json:"tmdb_id"`
	MediaType  string `json:"media_type,omitempty"`
	Title      string `json:"title,omitempty"`
	Year       *int   `json:"year,omitempty"`
}

func (s *Service) strmScrapeRematch(ctx context.Context, r Request) (any, error) {
	if s.StrmScrape == nil {
		return nil, errors.New("STRM 刮削服务未就绪")
	}
	var p scrapeRematchParams
	if err := decodeParams(r.Params, &p); err != nil || p.StrmTaskID <= 0 || p.ItemID == "" || p.TMDBID == "" {
		return nil, errors.New("rematch 需要提供 item_id、--tmdb 与 --task")
	}
	if p.MediaType == "" {
		p.MediaType = strmscrape.MediaTypeTV
	}
	item, running, err := s.StrmScrape.Rematch(ctx, strmscrape.RematchRequest{
		StrmTaskID: p.StrmTaskID,
		ItemID:     p.ItemID,
		TMDBID:     p.TMDBID,
		MediaType:  p.MediaType,
		Title:      p.Title,
		Year:       p.Year,
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"success": true, "running": running, "item": item, "progress": s.StrmScrape.GetProgress()}, nil
}

type scrapeItemParams struct {
	StrmTaskID int64  `json:"strm_task_id"`
	ItemID     string `json:"item_id"`
	ClearMatch bool   `json:"clear_match,omitempty"`
}

func (s *Service) strmScrapeRescrape(ctx context.Context, r Request) (any, error) {
	if s.StrmScrape == nil {
		return nil, errors.New("STRM 刮削服务未就绪")
	}
	var p scrapeItemParams
	if err := decodeParams(r.Params, &p); err != nil || p.StrmTaskID <= 0 || p.ItemID == "" {
		return nil, errors.New("rescrape 需要提供 item_id 与 --task")
	}
	item, running, err := s.StrmScrape.Rescrape(ctx, strmscrape.RescrapeRequest{
		StrmTaskID: p.StrmTaskID,
		ItemID:     p.ItemID,
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"success": true, "running": running, "item": item, "progress": s.StrmScrape.GetProgress()}, nil
}

func (s *Service) strmScrapeMarkNormal(ctx context.Context, r Request) (any, error) {
	if s.StrmScrape == nil {
		return nil, errors.New("STRM 刮削服务未就绪")
	}
	var p scrapeItemParams
	if err := decodeParams(r.Params, &p); err != nil || p.StrmTaskID <= 0 || p.ItemID == "" {
		return nil, errors.New("mark-normal 需要提供 item_id 与 --task")
	}
	item, err := s.StrmScrape.MarkNormal(ctx, strmscrape.MarkNormalRequest{
		StrmTaskID: p.StrmTaskID,
		ItemID:     p.ItemID,
		ClearMatch: p.ClearMatch,
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"success": true, "item": item}, nil
}

func (s *Service) strmScrapeReindex(ctx context.Context, r Request) (any, error) {
	if s.StrmScrape == nil {
		return nil, errors.New("STRM 刮削服务未就绪")
	}
	var p strmTaskParams
	if err := decodeParams(r.Params, &p); err != nil || p.TaskID <= 0 {
		return nil, errors.New("--task 必须是正整数")
	}
	if err := s.StrmScrape.RebuildIndex(ctx, p.TaskID); err != nil {
		return nil, err
	}
	return map[string]any{"success": true, "strm_task_id": p.TaskID}, nil
}

func (s *Service) strmScrapeSettings(_ context.Context, _ Request) (any, error) {
	if s.StrmScrape == nil {
		return nil, errors.New("STRM 刮削服务未就绪")
	}
	cfg := s.StrmScrape.GetSettings()
	cfg.ProxyPassword = ""
	if cfg.TmdbAPIKey != "" {
		cfg.TmdbAPIKey = "***"
	}
	return cfg, nil
}
