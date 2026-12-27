package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ---------- Organize Plan, Validate, Apply (+ --publish) ----------

const planVersion = 1

var validPlanOps = map[string]bool{
	"mkdir":       true,
	"relocate":    true,
	"move":        true,
	"rename":      true,
	"trash":       true,
	"rmdir_empty": true,
}

type PlanDocument struct {
	Version     int      `json:"version"`
	AccountID   int64    `json:"account_id,omitempty"`
	GeneratedAt string   `json:"generated_at,omitempty"`
	Note        string   `json:"note,omitempty"`
	Actions     []Action `json:"actions"`
}

func validatePlanDocument(doc *PlanDocument) ([]string, map[string]int, []string, error) {
	if doc == nil {
		return nil, nil, nil, errors.New("计划不能为空")
	}
	if doc.Version == 0 {
		doc.Version = planVersion
	}
	if doc.Version != planVersion {
		return nil, nil, nil, fmt.Errorf("计划版本 %d 不受支持（仅支持 %d）", doc.Version, planVersion)
	}
	if doc.Actions == nil {
		return nil, nil, nil, errors.New("缺少 actions 数组")
	}
	summary := map[string]int{"total": len(doc.Actions)}
	var unfilled []string
	for i := range doc.Actions {
		a := &doc.Actions[i]
		a.Op = strings.TrimSpace(a.Op)
		if !validPlanOps[a.Op] {
			return nil, nil, nil, fmt.Errorf("actions[%d] 的 op=%q 不支持", i, a.Op)
		}
		if strings.TrimSpace(a.ID) == "" {
			a.ID = fmt.Sprintf("a%d", i+1)
		}
		if a.Path != "" {
			a.Path = normalizePath(a.Path)
		}
		if a.SrcPath != "" {
			a.SrcPath = normalizePath(a.SrcPath)
		}
		if a.DstDir != "" {
			a.DstDir = normalizePath(a.DstDir)
		}
		switch a.Op {
		case "mkdir", "rmdir_empty":
			if a.Path == "" {
				return nil, nil, nil, fmt.Errorf("actions[%d] (op=%s) 缺少必填字段 path", i, a.Op)
			}
		case "move":
			if a.DstDir == "" {
				unfilled = append(unfilled, a.ID)
			}
		case "rename":
			if a.To == "" {
				unfilled = append(unfilled, a.ID)
			}
		case "relocate":
			if a.DstDir == "" && a.To == "" {
				unfilled = append(unfilled, a.ID)
			}
		}
		if (a.Op == "relocate" || a.Op == "move" || a.Op == "rename" || a.Op == "trash") && a.SrcID == "" && a.SrcPath == "" {
			return nil, nil, nil, fmt.Errorf("actions[%d] (op=%s) 需要 src_id 或 src_path 其中之一", i, a.Op)
		}
		summary[a.Op]++
	}
	ordered, err := (Plan{Version: doc.Version, Actions: doc.Actions}).Ordered()
	if err != nil {
		return nil, nil, nil, err
	}
	order := make([]string, len(ordered))
	for i, a := range ordered {
		order[i] = a.ID
	}
	return order, summary, unfilled, nil
}

type organizePlanParams struct {
	Source       string   `json:"source"`
	Library      string   `json:"library,omitempty"`
	Depth        int      `json:"depth,omitempty"`
	OnlyUntagged bool     `json:"only_untagged,omitempty"`
	Ignore       []string `json:"ignore,omitempty"`
}

func (s *Service) organizePlan(ctx context.Context, r Request) (any, error) {
	acc, err := s.activeAccount(ctx, r.Account)
	if err != nil {
		return nil, err
	}
	var p organizePlanParams
	if err := decodeParams(r.Params, &p); err != nil || strings.TrimSpace(p.Source) == "" {
		return nil, errors.New("organize plan 需要源目录路径")
	}
	if p.Depth <= 0 {
		p.Depth = 3
	}
	ignore := p.Ignore
	if len(ignore) == 0 {
		ignore = s.loadCLIConfig(ctx).IgnoreDirs
	}
	res, err := s.scanLibrary(ctx, acc, p.Source, p.Depth, r.Refresh, ignore)
	if err != nil {
		return nil, err
	}
	targetLibrary := p.Library
	if targetLibrary == "" {
		targetLibrary = res.Path
	}

	actions := []Action{}
	counter := 0
	nextID := func() string {
		counter++
		return fmt.Sprintf("a%d", counter)
	}

	for _, sh := range res.Shows {
		if p.OnlyUntagged && sh.Parsed.Tagged {
			continue
		}
		if !sh.Parsed.Tagged {
			actions = append(actions, Action{
				ID:      nextID(),
				Op:      "rename",
				SrcID:   sh.ID,
				SrcPath: sh.Path,
				To:      "",
				Reason:  "缺少 {tmdb-xxx} 标签，待 AI 确认 TMDB ID 后补全目录名",
				Metadata: map[string]any{
					"current_title":    sh.Parsed.Title,
					"year":             sh.Parsed.Year,
					"video_count":      sh.VideoCount,
					"suggested_format": "标题 (年份) {tmdb-数字}",
				},
			})
		}
		groups, orphans := companionGroups(sh.LooseFiles)
		for _, cg := range groups {
			v := cg.video
			var season *int
			var source string
			if v.Episode == nil {
				season, source = nil, "none"
			} else if v.Season != nil {
				season, source = v.Season, "sxxexx"
			} else if v.SeasonHint != nil {
				season, source = v.SeasonHint, "title_hint"
			} else {
				one := 1
				season, source = &one, "default_single_season"
			}
			dstDir := ""
			reason := "无法从文件名确定季集号，可能是剧场版/特典/原盘，待 AI 判定归属"
			if season != nil {
				dstDir = joinPath(sh.Path, formatSeasonDir(*season))
				reason = "作品根目录下的散落分集，待归入季目录"
			}
			vidID := nextID()
			actions = append(actions, Action{
				ID:      vidID,
				Op:      "relocate",
				SrcPath: joinPath(sh.Path, v.Name),
				DstDir:  dstDir,
				To:      "",
				Reason:  reason,
				Metadata: map[string]any{
					"parsed":              v,
					"season_guess":        season,
					"season_guess_source": source,
					"companion_count":     len(cg.companions),
					"sibling_video_count": len(groups),
				},
			})
			for _, comp := range cg.companions {
				actions = append(actions, Action{
					ID:      nextID(),
					Op:      "relocate",
					SrcPath: joinPath(sh.Path, comp.Name),
					DstDir:  dstDir,
					To:      "",
					Reason:  fmt.Sprintf("随 %s 一起归位的附属文件；改名时须与视频同名，只保留后缀差异，否则 Emby 认不出", v.Name),
					Metadata: map[string]any{
						"parsed":  comp,
						"follows": vidID,
					},
				})
			}
		}
		for _, orp := range orphans {
			if orp.Kind == "subtitle" || orp.Kind == "metadata" {
				actions = append(actions, Action{
					ID:       nextID(),
					Op:       "relocate",
					SrcPath:  joinPath(sh.Path, orp.Name),
					DstDir:   "",
					To:       "",
					Reason:   "认不出归属视频的附属文件，待 AI 判定",
					Metadata: map[string]any{"parsed": orp},
				})
			}
		}
	}

	for _, lf := range res.LooseFiles {
		if lf.Kind != "video" && lf.Kind != "subtitle" {
			continue
		}
		actions = append(actions, Action{
			ID:      nextID(),
			Op:      "relocate",
			SrcPath: joinPath(res.Path, lf.Name),
			DstDir:  "",
			To:      "",
			Reason:  "库根下的散落文件，待 AI 判定归属作品与季",
			Metadata: map[string]any{
				"parsed":         lf,
				"target_library": targetLibrary,
			},
		})
	}

	return PlanDocument{
		Version:     planVersion,
		AccountID:   acc.ID,
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		Note:        fmt.Sprintf("由 `litepan organize plan %s` 生成的骨架。空的 dst_dir / to 需要 AI 填写；不需要的 action 直接删掉。", p.Source),
		Actions:     actions,
	}, nil
}

type organizeApplyParams struct {
	Plan      PlanDocument `json:"plan"`
	Verify    *bool        `json:"verify,omitempty"`
	KeepGoing bool         `json:"keep_going,omitempty"`
	Publish   bool         `json:"publish,omitempty"`
	Detach    bool         `json:"detach,omitempty"`
	Title     string       `json:"title,omitempty"`
}

func (s *Service) organizeApply(ctx context.Context, r Request) (any, error) {
	acc, err := s.activeAccount(ctx, r.Account)
	if err != nil {
		return nil, err
	}
	var p organizeApplyParams
	if err := decodeParams(r.Params, &p); err != nil {
		return nil, errors.New("无法解析整理计划")
	}
	_, _, unfilled, err := validatePlanDocument(&p.Plan)
	if err != nil {
		return nil, err
	}
	if r.Commit && len(unfilled) > 0 {
		sample := unfilled
		if len(sample) > 5 {
			sample = sample[:5]
		}
		return nil, fmt.Errorf("%d 条 action 的 dst_dir 与 to 都是空的（%s），请先填完或删掉", len(unfilled), strings.Join(sample, ", "))
	}
	verify := true
	if p.Verify != nil {
		verify = *p.Verify
	}
	plan := Plan{Version: p.Plan.Version, Actions: p.Plan.Actions}
	title := p.Title
	if title == "" {
		title = fmt.Sprintf("organize apply (%d actions)", len(plan.Actions))
	}
	report, proj, journalID, err := s.executePlan(ctx, acc, plan, PlanOptions{
		Commit:          r.Commit,
		Verify:          verify,
		ContinueOnError: p.KeepGoing,
		Title:           title,
	})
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

	if p.Publish {
		if !r.Commit {
			out["publish"] = map[string]any{"skipped": true, "reason": "预演模式不触发 publish，需加 --commit"}
		} else if !report.OK() {
			out["publish"] = map[string]any{"skipped": true, "reason": "整理执行存在失败步骤，跳过 publish"}
		} else {
			moves := landedPublishMoves(plan, report)
			if len(moves) == 0 {
				out["publish"] = map[string]any{"skipped": true, "reason": "计划里没有落进库的条目，跳过 publish"}
			} else {
				pubRes, perr := s.taskPublish(ctx, Request{
					Command: "task publish",
					Account: acc.ID,
					Params:  mustMarshal(publishParams{Moves: moves, Detach: p.Detach}),
				})
				if perr != nil {
					out["publish"] = map[string]any{"failed": 1, "error": perr.Error()}
				} else {
					out["publish"] = pubRes
				}
			}
		}
	}
	return out, nil
}

func landedPublishMoves(plan Plan, report ApplyReport) []publishMove {
	resByID := make(map[string]ActionResult, len(report.Results))
	for _, r := range report.Results {
		resByID[r.ID] = r
	}
	var moves []publishMove
	for _, a := range plan.Actions {
		if a.Op != "relocate" && a.Op != "move" && a.Op != "rename" {
			continue
		}
		res, ok := resByID[a.ID]
		if !ok {
			continue
		}
		if res.Status != "done" && !(res.Status == "skipped" && strings.HasPrefix(res.Detail, "已在")) {
			continue
		}
		src := ""
		srcParent, srcName := "", ""
		if a.SrcPath != "" {
			src = normalizePath(a.SrcPath)
			srcParent, srcName = splitParent(src)
		}
		newName := a.To
		if newName == "" {
			newName = srcName
		}
		dstDir := a.DstDir
		if dstDir == "" {
			dstDir = srcParent
		}
		if newName != "" && dstDir != "" {
			moves = append(moves, publishMove{Src: src, Dst: joinPath(dstDir, newName)})
		}
	}
	return moves
}

// validatePlanFileClient validates a local plan JSON file without requiring server calls.
func validatePlanFileClient(filePath string, readFile func(string) ([]byte, error)) (map[string]any, error) {
	raw, err := readFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("计划文件读取失败：%w", err)
	}
	var doc PlanDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("计划文件不是合法 JSON：%w", err)
	}
	order, summary, unfilled, err := validatePlanDocument(&doc)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"valid":            true,
		"summary":          summary,
		"unfilled_actions": unfilled,
		"execution_order":  order,
	}, nil
}
