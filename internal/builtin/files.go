package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"litepan/internal/domain"
)

// ---------- File Commands ----------

type lsParams struct {
	Path     string `json:"path,omitempty"`
	FileID   string `json:"file_id,omitempty"`
	DirsOnly bool   `json:"dirs_only,omitempty"`
	Parse    bool   `json:"parse,omitempty"`
}

func (s *Service) list(ctx context.Context, r Request) (any, error) {
	acc, err := s.activeAccount(ctx, r.Account)
	if err != nil {
		return nil, err
	}
	var p lsParams
	_ = decodeParams(r.Params, &p)
	targetPath := p.Path
	if targetPath == "" {
		targetPath = r.Text
	}
	if targetPath == "" {
		targetPath = "/"
	}

	var parentID, display string
	if p.FileID != "" {
		parentID = p.FileID
		display = p.Path
		if display == "" {
			display = fmt.Sprintf("(id=%s)", p.FileID)
		}
	} else {
		id, err := s.directory(ctx, acc, targetPath, r.Refresh)
		if err != nil {
			return nil, err
		}
		parentID = id
		display = normalizePath(targetPath)
	}

	entries, err := s.Files.List(ctx, r.Account, parentID, r.Refresh)
	if err != nil {
		return nil, errors.New("无法读取目录，请检查账号授权和路径")
	}

	if !p.Parse {
		items := make([]Item, 0, len(entries))
		for _, e := range entries {
			if p.DirsOnly && !e.IsDir {
				continue
			}
			items = append(items, domainFileToItem(e))
		}
		return map[string]any{"path": display, "parent_id": parentID, "count": len(items), "items": items}, nil
	}

	items := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		if p.DirsOnly && !e.IsDir {
			continue
		}
		it := domainFileToItem(e)
		row := map[string]any{
			"id":       it.ID,
			"name":     it.Name,
			"size":     it.Size,
			"is_dir":   it.IsDir,
			"mod_time": it.ModTime,
		}
		if !e.IsDir {
			row["parsed"] = guessEpisode(e.Name)
		}
		items = append(items, row)
	}
	return map[string]any{"path": display, "parent_id": parentID, "count": len(items), "items": items}, nil
}

type treeParams struct {
	Path  string `json:"path,omitempty"`
	Depth int    `json:"depth,omitempty"`
}

func (s *Service) tree(ctx context.Context, r Request) (any, error) {
	acc, err := s.activeAccount(ctx, r.Account)
	if err != nil {
		return nil, err
	}
	var p treeParams
	_ = decodeParams(r.Params, &p)
	if p.Path == "" {
		p.Path = "/"
	}
	if p.Depth <= 0 {
		p.Depth = 2
	}
	entries, err := s.walkDir(ctx, acc, p.Path, p.Depth, r.Refresh)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"root":  normalizePath(p.Path),
		"depth": p.Depth,
		"count": len(entries),
		"items": entries,
	}, nil
}

type findParams struct {
	Keyword  string `json:"keyword"`
	Under    string `json:"under,omitempty"`
	Depth    int    `json:"depth,omitempty"`
	DirsOnly bool   `json:"dirs_only,omitempty"`
}

func (s *Service) find(ctx context.Context, r Request) (any, error) {
	acc, err := s.activeAccount(ctx, r.Account)
	if err != nil {
		return nil, err
	}
	var p findParams
	if err := decodeParams(r.Params, &p); err != nil || strings.TrimSpace(p.Keyword) == "" {
		return nil, errors.New("find 需要提供搜索关键词")
	}
	if p.Under == "" {
		p.Under = "/"
	}
	if p.Depth <= 0 {
		p.Depth = 3
	}
	entries, err := s.walkDir(ctx, acc, p.Under, p.Depth, r.Refresh)
	if err != nil {
		return nil, err
	}
	needle := strings.ToLower(p.Keyword)
	hits := make([]WalkEntry, 0)
	for _, e := range entries {
		if p.DirsOnly && !e.IsDir {
			continue
		}
		if strings.Contains(strings.ToLower(e.Name), needle) {
			hits = append(hits, e)
		}
	}
	return map[string]any{"keyword": p.Keyword, "count": len(hits), "items": hits}, nil
}

type mkdirParams struct {
	Path string `json:"path"`
}

func (s *Service) mkdir(ctx context.Context, r Request) (any, error) {
	acc, err := s.activeAccount(ctx, r.Account)
	if err != nil {
		return nil, err
	}
	var p mkdirParams
	if err := decodeParams(r.Params, &p); err != nil || strings.TrimSpace(p.Path) == "" {
		return nil, errors.New("mkdir 需要提供目录路径")
	}
	norm := normalizePath(p.Path)
	plan := Plan{Version: 1, Actions: []Action{{ID: "mkdir_1", Op: "mkdir", Path: norm}}}
	return s.runPlanResponse(ctx, acc, plan, PlanOptions{Commit: r.Commit, Verify: true, Title: "mkdir " + norm})
}

type mvParams struct {
	Source   string `json:"source,omitempty"`
	Dest     string `json:"dest"`
	FileID   string `json:"file_id,omitempty"`
	RenameTo string `json:"rename_to,omitempty"`
	Create   *bool  `json:"create,omitempty"`
}

func (s *Service) mv(ctx context.Context, r Request) (any, error) {
	acc, err := s.activeAccount(ctx, r.Account)
	if err != nil {
		return nil, err
	}
	var p mvParams
	if err := decodeParams(r.Params, &p); err != nil || strings.TrimSpace(p.Dest) == "" {
		return nil, errors.New("mv 需要提供源和目标目录")
	}
	if p.Source == "" && p.FileID == "" {
		return nil, errors.New("需要提供源路径，或用 --id 指定 file_id")
	}
	create := true
	if p.Create != nil {
		create = *p.Create
	}
	dstNorm := normalizePath(p.Dest)
	if !create {
		existing, err := s.tryResolve(ctx, acc, dstNorm, false)
		if err != nil {
			return nil, err
		}
		if existing == nil {
			return nil, fmt.Errorf("目标目录不存在：%s", dstNorm)
		}
	}
	var actions []Action
	var deps []string
	if create {
		actions = append(actions, Action{ID: "mkdir_dest", Op: "mkdir", Path: dstNorm})
		deps = append(deps, "mkdir_dest")
	}
	act := Action{ID: "mv_1", Op: "relocate", DstDir: dstNorm, DependsOn: deps, SrcID: p.FileID, To: p.RenameTo}
	if p.Source != "" {
		act.SrcPath = normalizePath(p.Source)
	}
	actions = append(actions, act)
	title := fmt.Sprintf("mv %s → %s", firstNonEmpty(act.SrcPath, act.SrcID), dstNorm)
	return s.runPlanResponse(ctx, acc, Plan{Version: 1, Actions: actions}, PlanOptions{Commit: r.Commit, Verify: true, Title: title})
}

type renameParams struct {
	Path    string `json:"path,omitempty"`
	NewName string `json:"new_name"`
	FileID  string `json:"file_id,omitempty"`
}

func (s *Service) rename(ctx context.Context, r Request) (any, error) {
	acc, err := s.activeAccount(ctx, r.Account)
	if err != nil {
		return nil, err
	}
	var p renameParams
	if err := decodeParams(r.Params, &p); err != nil || strings.TrimSpace(p.NewName) == "" {
		return nil, errors.New("rename 需要提供目标和新名称")
	}
	if strings.Contains(p.NewName, "/") {
		return nil, errors.New("新名称不能包含 /")
	}
	if p.Path == "" && p.FileID == "" {
		return nil, errors.New("需要提供路径，或用 --id 指定 file_id")
	}
	act := Action{ID: "rename_1", Op: "rename", SrcID: p.FileID, To: p.NewName}
	if p.Path != "" {
		act.SrcPath = normalizePath(p.Path)
	}
	title := fmt.Sprintf("rename %s → %s", firstNonEmpty(act.SrcPath, act.SrcID), p.NewName)
	return s.runPlanResponse(ctx, acc, Plan{Version: 1, Actions: []Action{act}}, PlanOptions{Commit: r.Commit, Verify: true, Title: title})
}

type rmParams struct {
	Paths []string `json:"paths"`
}

func (s *Service) rm(ctx context.Context, r Request) (any, error) {
	acc, err := s.activeAccount(ctx, r.Account)
	if err != nil {
		return nil, err
	}
	var p rmParams
	if err := decodeParams(r.Params, &p); err != nil || len(p.Paths) == 0 {
		return nil, errors.New("rm 需要提供至少一个路径")
	}
	actions := make([]Action, 0, len(p.Paths))
	for i, raw := range p.Paths {
		actions = append(actions, Action{
			ID:      fmt.Sprintf("trash_%d", i+1),
			Op:      "trash",
			SrcPath: normalizePath(raw),
		})
	}
	return s.runPlanResponse(ctx, acc, Plan{Version: 1, Actions: actions}, PlanOptions{
		Commit:          r.Commit,
		Verify:          true,
		ContinueOnError: true,
		Title:           fmt.Sprintf("rm %d 项", len(p.Paths)),
	})
}

func (s *Service) runPlanResponse(ctx context.Context, acc *domain.Account, plan Plan, opts PlanOptions) (any, error) {
	report, proj, journalID, err := s.executePlan(ctx, acc, plan, opts)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"ok":        report.OK(),
		"dry_run":   report.DryRun,
		"projected": proj,
		"report":    report,
	}
	if journalID != "" {
		out["journal_id"] = journalID
	}
	return out, nil
}

type historyParams struct {
	Limit int `json:"limit,omitempty"`
}

func (s *Service) organizeHistory(ctx context.Context, r Request) (any, error) {
	if s.CLIState == nil {
		return nil, errors.New("CLI 状态存储未就绪")
	}
	var p historyParams
	_ = decodeParams(r.Params, &p)
	journals, err := s.CLIState.ListJournals(ctx, r.Account, p.Limit)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(journals))
	for _, j := range journals {
		var rep ApplyReport
		_ = json.Unmarshal([]byte(j.ReportJSON), &rep)
		out = append(out, map[string]any{
			"id":         j.ID,
			"account_id": j.AccountID,
			"title":      j.Title,
			"created_at": j.CreatedAt,
			"counts":     rep.Counts,
		})
	}
	return map[string]any{"count": len(out), "journals": out}, nil
}

type undoParams struct {
	JournalID string `json:"journal_id,omitempty"`
}

func (s *Service) organizeUndo(ctx context.Context, r Request) (any, error) {
	if s.CLIState == nil {
		return nil, errors.New("CLI 状态存储未就绪")
	}
	acc, err := s.activeAccount(ctx, r.Account)
	if err != nil {
		return nil, err
	}
	var p undoParams
	_ = decodeParams(r.Params, &p)
	id := strings.TrimSpace(p.JournalID)
	if id == "" {
		list, err := s.CLIState.ListJournals(ctx, r.Account, 1)
		if err != nil || len(list) == 0 {
			return nil, errors.New("没有可回滚的执行记录")
		}
		id = list[0].ID
	}
	j, err := s.CLIState.GetJournal(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("找不到执行记录：%s", id)
	}
	if j.AccountID != acc.ID {
		return nil, fmt.Errorf("执行记录 %s 属于账号 %d，与当前账号 %d 不符", id, j.AccountID, acc.ID)
	}
	var prev ApplyReport
	if err := json.Unmarshal([]byte(j.ReportJSON), &prev); err != nil {
		return nil, errors.New("无法解析流水账记录")
	}
	undoPlan := buildUndoPlan(prev)
	if len(undoPlan.Actions) == 0 {
		return map[string]any{"ok": true, "journal_id": id, "message": "该记录没有可回滚的步骤（删除操作需在网盘回收站还原）"}, nil
	}
	return s.runPlanResponse(ctx, acc, undoPlan, PlanOptions{
		Commit:          r.Commit,
		Verify:          true,
		ContinueOnError: true,
		Title:           "undo " + id,
	})
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
