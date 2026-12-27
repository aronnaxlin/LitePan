package builtin

import (
	"context"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"litepan/internal/offlinedownload"
)

var reBTIH = regexp.MustCompile(`(?i)urn:btih:([a-z0-9]+)`)

// extractInfoHash parses a magnet URL and returns a 40-char lowercase hex info_hash (hex or base32).
func extractInfoHash(magnetURL string) string {
	u, err := url.Parse(strings.TrimSpace(magnetURL))
	if err != nil || !strings.EqualFold(u.Scheme, "magnet") {
		return ""
	}
	for _, xt := range u.Query()["xt"] {
		m := reBTIH.FindStringSubmatch(xt)
		if len(m) < 2 {
			continue
		}
		tok := m[1]
		switch len(tok) {
		case 40:
			if _, err := hex.DecodeString(tok); err == nil {
				return strings.ToLower(tok)
			}
		case 32:
			raw, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(tok))
			if err == nil && len(raw) == 20 {
				return hex.EncodeToString(raw)
			}
		}
	}
	return ""
}

func matchSubmittedOfflineTasks(urls []string, tasks []offlinedownload.Task, submittedAfter float64) ([]offlinedownload.Task, []string) {
	matched := make([]offlinedownload.Task, 0, len(urls))
	seen := map[string]bool{}
	unmatched := make([]string, 0)

	for _, rawURL := range urls {
		trimmed := strings.TrimSpace(rawURL)
		ih := extractInfoHash(trimmed)
		var cands []offlinedownload.Task
		for _, t := range tasks {
			if ih != "" {
				if strings.EqualFold(strings.TrimSpace(t.InfoHash), ih) {
					cands = append(cands, t)
				}
			} else if strings.TrimSpace(t.Source) == trimmed {
				cands = append(cands, t)
			}
		}
		if len(cands) == 0 {
			unmatched = append(unmatched, rawURL)
			continue
		}
		sort.Slice(cands, func(i, j int) bool {
			ti := cands[i].CreatedAt
			if ti == 0 {
				ti = cands[i].UpdatedAt
			}
			tj := cands[j].CreatedAt
			if tj == 0 {
				tj = cands[j].UpdatedAt
			}
			return ti > tj
		})
		chosen := cands[0]
		if submittedAfter > 0 {
			for _, c := range cands {
				if c.CreatedAt >= submittedAfter {
					chosen = c
					break
				}
			}
		}
		if !seen[chosen.TaskID] {
			seen[chosen.TaskID] = true
			matched = append(matched, chosen)
		}
	}
	return matched, unmatched
}

func (s *Service) offlineCaps(ctx context.Context, r Request) (any, error) {
	if s.OfflineDownloads == nil {
		return nil, errors.New("离线下载服务未就绪")
	}
	return s.OfflineDownloads.Capabilities(ctx, r.Account)
}

type offlineAddParams struct {
	URLs         []string `json:"urls"`
	Dest         string   `json:"dest,omitempty"`
	ProviderKind string   `json:"provider_kind,omitempty"`
}

func (s *Service) offlineAdd(ctx context.Context, r Request) (any, error) {
	if s.OfflineDownloads == nil {
		return nil, errors.New("离线下载服务未就绪")
	}
	acc, err := s.activeAccount(ctx, r.Account)
	if err != nil {
		return nil, err
	}
	var p offlineAddParams
	if err := decodeParams(r.Params, &p); err != nil || len(p.URLs) == 0 {
		return nil, errors.New("offline add 需要至少一个磁力或直链")
	}
	var targetParentID, targetDisplayPath string
	if strings.TrimSpace(p.Dest) != "" {
		res, _, err := s.ensureDir(ctx, acc, p.Dest)
		if err != nil {
			return nil, err
		}
		targetParentID = res.ID
		targetDisplayPath = res.Path
	}

	submitAfter := float64(time.Now().Add(-5 * time.Second).Unix())
	created, err := s.OfflineDownloads.AddURLs(ctx, offlinedownload.AddURLParams{
		AccountID:         acc.ID,
		ProviderKind:      p.ProviderKind,
		URLs:              p.URLs,
		TargetParentID:    targetParentID,
		TargetDisplayPath: targetDisplayPath,
	})
	if err != nil {
		return nil, err
	}

	matched := make([]offlinedownload.Task, 0, len(created))
	var unmatched []string
	if len(created) == len(p.URLs) {
		matched = created
	} else {
		allTasks, _ := s.OfflineDownloads.List(ctx, acc.ID, false)
		combined := append(append([]offlinedownload.Task{}, created...), allTasks...)
		matched, unmatched = matchSubmittedOfflineTasks(p.URLs, combined, submitAfter)
	}

	taskIDs := make([]string, 0, len(matched))
	for _, t := range matched {
		if t.TaskID != "" {
			taskIDs = append(taskIDs, t.TaskID)
		}
	}
	out := map[string]any{
		"success":   true,
		"submitted": len(p.URLs),
		"task_ids":  taskIDs,
		"data":      created,
	}
	if len(unmatched) > 0 {
		out["unmatched"] = unmatched
	}
	return out, nil
}

func (s *Service) offlineList(ctx context.Context, r Request) (any, error) {
	if s.OfflineDownloads == nil {
		return nil, errors.New("离线下载服务未就绪")
	}
	if r.Refresh {
		if err := s.OfflineDownloads.Refresh(ctx, r.Account, true); err != nil {
			return nil, err
		}
	}
	tasks, err := s.OfflineDownloads.List(ctx, r.Account, false)
	if err != nil {
		return nil, err
	}
	if tasks == nil {
		tasks = []offlinedownload.Task{}
	}
	return map[string]any{"count": len(tasks), "tasks": tasks}, nil
}

type offlineRMParams struct {
	TaskIDs []string `json:"task_ids"`
}

func (s *Service) offlineRM(ctx context.Context, r Request) (any, error) {
	if s.OfflineDownloads == nil {
		return nil, errors.New("离线下载服务未就绪")
	}
	var p offlineRMParams
	if err := decodeParams(r.Params, &p); err != nil || len(p.TaskIDs) == 0 {
		return nil, errors.New("offline rm 需要至少一个任务 ID")
	}
	res := s.OfflineDownloads.BatchDelete(ctx, p.TaskIDs)
	return map[string]any{
		"success":         len(res.FailedTaskIDs) == 0,
		"deleted":         res.DeletedTaskIDs,
		"failed_task_ids": res.FailedTaskIDs,
		"failed_messages": res.FailedMessages,
	}, nil
}
