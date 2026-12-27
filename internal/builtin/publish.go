package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"litepan/internal/domain"
	"litepan/internal/store"
	"litepan/internal/strmscrape"
)

const (
	publishMediaDirDepth = 3
	embyBindingPrefix    = "emby_binding:"
)

// ---------- task list & health ----------

func (s *Service) taskList(ctx context.Context, r Request) (any, error) {
	payload := map[string]any{}
	errs := map[string]string{}

	if s.MediaOrganize != nil {
		if tasks, err := s.MediaOrganize.ListTasks(ctx); err == nil {
			out := make([]map[string]any, 0, len(tasks))
			for _, t := range tasks {
				var errMsg string
				if len(t.LastRunResult) > 0 {
					var lr map[string]any
					if json.Unmarshal(t.LastRunResult, &lr) == nil {
						errMsg = asStr(lr["error"])
					}
				}
				out = append(out, map[string]any{
					"id":            t.ID,
					"task_name":     t.TaskName,
					"account_id":    t.AccountID,
					"status":        t.Status,
					"error_message": errMsg,
				})
			}
			payload["media_organize"] = out
		} else {
			errs["media_organize"] = err.Error()
		}
	}
	if s.CacheRetention != nil {
		if data, err := s.cacheList(ctx, r); err == nil {
			if m, ok := data.(map[string]any); ok {
				payload["cache_retention"] = m["configs"]
			}
		} else {
			errs["cache_retention"] = err.Error()
		}
	}
	if s.Strm != nil {
		if data, err := s.strmList(ctx, r); err == nil {
			if m, ok := data.(map[string]any); ok {
				payload["strm"] = m["tasks"]
			}
		} else {
			errs["strm"] = err.Error()
		}
	}
	if len(errs) > 0 {
		payload["errors"] = errs
	}
	return payload, nil
}

func (s *Service) taskHealth(ctx context.Context, r Request) (any, error) {
	raw, err := s.taskList(ctx, r)
	if err != nil {
		return nil, err
	}
	payload, _ := raw.(map[string]any)
	problems := make([]map[string]any, 0)

	if errs, ok := payload["errors"].(map[string]string); ok {
		for k, msg := range errs {
			problems = append(problems, map[string]any{"kind": k, "message": msg})
		}
	}
	check := func(kind, statusKey string) {
		items, ok := payload[kind].([]map[string]any)
		if !ok {
			return
		}
		for _, item := range items {
			st := fmt.Sprint(item[statusKey])
			if st == "<nil>" {
				st = ""
			}
			errMsg := fmt.Sprint(item["error_message"])
			if errMsg == "<nil>" {
				errMsg = ""
			}
			if errMsg != "" || st == "failed" || st == "error" {
				name := firstNonEmpty(
					asStr(item["task_name"]),
					asStr(item["name"]),
					asStr(item["path"]),
					fmt.Sprint(item["id"]),
				)
				problems = append(problems, map[string]any{
					"kind":   kind,
					"id":     item["id"],
					"name":   name,
					"status": st,
					"error":  errMsg,
					"hint":   healthHint(errMsg, st),
				})
			}
		}
	}
	check("media_organize", "status")
	check("cache_retention", "last_refresh_status")
	check("strm", "last_scan_status")

	return map[string]any{
		"problem_count": len(problems),
		"problems":      problems,
	}, nil
}

func healthHint(errMsg, status string) string {
	switch {
	case strings.Contains(errMsg, "20018"):
		return "115 报「文件不存在或已删除」，多半有残留的损坏目录。定位并清理后重跑缓存任务"
	case strings.Contains(errMsg, "990003"):
		return "删除源位置空目录失败，通常无害；反复出现可手动清理该目录"
	case strings.Contains(errMsg, "缓存"):
		return "与同账号缓存保持任务互斥，等它跑完再触发"
	case strings.Contains(errMsg, "20130827") || strings.Contains(errMsg, "限流"):
		return "115 限流，调大缓存任务的 api_interval 后重试"
	case status == "failed" || status == "error":
		return "查看 `litepan task list` 的 error_message，或检查 LitePan 日志"
	default:
		return ""
	}
}

func asStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// ---------- Path -> Emby library bindings (stored in cli_kv) ----------

type embyBinding struct {
	Path      string `json:"path"`
	LibraryID string `json:"library_id"`
	ConfigID  string `json:"config_id,omitempty"`
}

type bindingParams struct {
	Action    string `json:"action"` // list | set | rm
	Path      string `json:"path,omitempty"`
	LibraryID string `json:"library_id,omitempty"`
	ConfigID  string `json:"config_id,omitempty"`
}

func (s *Service) taskBindings(ctx context.Context, r Request) (any, error) {
	if s.CLIState == nil {
		return nil, errors.New("CLI 状态存储未就绪")
	}
	var p bindingParams
	_ = decodeParams(r.Params, &p)
	if p.Action == "" {
		p.Action = "list"
	}
	switch p.Action {
	case "list":
		bindings, err := s.listEmbyBindings(ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"count": len(bindings), "bindings": bindings}, nil
	case "set":
		if strings.TrimSpace(p.Path) == "" || strings.TrimSpace(p.LibraryID) == "" {
			return nil, errors.New("绑定需要提供路径和 Emby 媒体库 ID")
		}
		norm := normalizePath(p.Path)
		raw, _ := json.Marshal(embyBinding{Path: norm, LibraryID: strings.TrimSpace(p.LibraryID), ConfigID: strings.TrimSpace(p.ConfigID)})
		if err := s.CLIState.SetKV(ctx, embyBindingPrefix+norm, string(raw)); err != nil {
			return nil, err
		}
		return map[string]any{"success": true, "path": norm, "library_id": p.LibraryID, "config_id": p.ConfigID}, nil
	case "rm":
		if strings.TrimSpace(p.Path) == "" {
			return nil, errors.New("请提供要移除绑定的路径")
		}
		norm := normalizePath(p.Path)
		if err := s.CLIState.DeleteKV(ctx, embyBindingPrefix+norm); err != nil {
			return nil, err
		}
		return map[string]any{"success": true, "removed": norm}, nil
	default:
		return nil, errors.New("未知 bindings 子命令，可选 list / set / rm")
	}
}

func (s *Service) listEmbyBindings(ctx context.Context) ([]embyBinding, error) {
	if s.CLIState == nil {
		return nil, nil
	}
	entries, err := s.CLIState.ListKVPrefix(ctx, embyBindingPrefix)
	if err != nil {
		return nil, err
	}
	out := make([]embyBinding, 0, len(entries))
	for _, e := range entries {
		var b embyBinding
		if json.Unmarshal([]byte(e.Value), &b) == nil && b.LibraryID != "" {
			if b.Path == "" {
				b.Path = strings.TrimPrefix(e.Key, embyBindingPrefix)
			}
			out = append(out, b)
		}
	}
	return out, nil
}

func matchEmbyBinding(bindings []embyBinding, p string) *embyBinding {
	norm := normalizePath(p)
	var best *embyBinding
	for i := range bindings {
		root := normalizePath(bindings[i].Path)
		if root == "/" || norm == root || strings.HasPrefix(norm, root+"/") {
			if best == nil || len(root) > len(normalizePath(best.Path)) {
				cp := bindings[i]
				best = &cp
			}
		}
	}
	return best
}

// ---------- Publish & Pipeline Jobs ----------

type publishStep struct {
	Step   string `json:"step"`
	Status string `json:"status"` // done | skipped | failed | detached
	Detail string `json:"detail,omitempty"`
}

type publishMove struct {
	Src string `json:"src,omitempty"`
	Dst string `json:"dst"`
}

type publishParams struct {
	Paths      []string      `json:"paths,omitempty"`
	Moves      []publishMove `json:"moves,omitempty"`
	Library    string        `json:"library,omitempty"`
	ConfigID   string        `json:"config_id,omitempty"`
	SkipStrm   bool          `json:"skip_strm,omitempty"`
	SkipScrape bool          `json:"skip_scrape,omitempty"`
	SkipEmby   bool          `json:"skip_emby,omitempty"`
	Detach     bool          `json:"detach,omitempty"`
	Timeout    int           `json:"timeout,omitempty"`
}

type pipelineParams struct {
	StrmTaskID    int64  `json:"strm_task_id,omitempty"`
	CacheConfigID int64  `json:"cache_config_id,omitempty"`
	Library       string `json:"library,omitempty"`
	ConfigID      string `json:"config_id,omitempty"`
	SkipScrape    bool   `json:"skip_scrape,omitempty"`
	SkipEmby      bool   `json:"skip_emby,omitempty"`
	Timeout       int    `json:"timeout,omitempty"`
}

type jobQueryParams struct {
	JobID string `json:"job_id,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

func (s *Service) taskJob(ctx context.Context, r Request) (any, error) {
	if s.CLIState == nil {
		return nil, errors.New("CLI 状态存储未就绪")
	}
	var p jobQueryParams
	_ = decodeParams(r.Params, &p)
	if p.JobID != "" {
		job, err := s.CLIState.GetPublishJob(ctx, p.JobID)
		if err != nil {
			return nil, fmt.Errorf("找不到任务：%s", p.JobID)
		}
		var result any
		_ = json.Unmarshal([]byte(job.ResultJSON), &result)
		return map[string]any{
			"id":         job.ID,
			"account_id": job.AccountID,
			"mode":       job.Mode,
			"status":     job.Status,
			"created_at": job.CreatedAt,
			"updated_at": job.UpdatedAt,
			"result":     result,
		}, nil
	}
	jobs, err := s.CLIState.ListPublishJobs(ctx, p.Limit)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(jobs))
	for _, j := range jobs {
		var result any
		_ = json.Unmarshal([]byte(j.ResultJSON), &result)
		out = append(out, map[string]any{
			"id":         j.ID,
			"account_id": j.AccountID,
			"mode":       j.Mode,
			"status":     j.Status,
			"created_at": j.CreatedAt,
			"updated_at": j.UpdatedAt,
			"result":     result,
		})
	}
	return map[string]any{"count": len(out), "jobs": out}, nil
}

type publishTarget struct {
	src  string
	dst  string
	task *domain.StrmTask
}

func (s *Service) taskPublish(ctx context.Context, r Request) (any, error) {
	if s.Strm == nil {
		return nil, errors.New("STRM 服务未就绪")
	}
	acc, err := s.activeAccount(ctx, r.Account)
	if err != nil {
		return nil, err
	}
	var p publishParams
	if err := decodeParams(r.Params, &p); err != nil {
		return nil, errors.New("publish 参数无效")
	}
	if p.Timeout <= 0 {
		p.Timeout = 900
	}
	var moves []publishMove
	seen := map[string]bool{}
	addMove := func(src, dst string) {
		d := normalizePath(dst)
		sr := ""
		if strings.TrimSpace(src) != "" {
			sr = normalizePath(src)
		}
		key := sr + "->" + d
		if d == "" || seen[key] {
			return
		}
		seen[key] = true
		moves = append(moves, publishMove{Src: sr, Dst: d})
	}
	for _, m := range p.Moves {
		addMove(m.Src, m.Dst)
	}
	for _, dp := range p.Paths {
		addMove("", dp)
	}
	if len(moves) == 0 {
		return nil, errors.New("publish 需要至少一个落点路径")
	}

	steps := make([]publishStep, 0)
	record := func(step, status, detail string) {
		steps = append(steps, publishStep{Step: step, Status: status, Detail: detail})
	}
	paths := make([]string, len(moves))
	for i, m := range moves {
		paths[i] = m.Dst
	}
	jobID := newShortID("pub")
	persist := func(status string, extra map[string]any) map[string]any {
		failed := 0
		for _, st := range steps {
			if st.Status == "failed" {
				failed++
			}
		}
		res := map[string]any{
			"job_id": jobID,
			"mode":   "targeted",
			"status": status,
			"paths":  paths,
			"steps":  steps,
			"failed": failed,
		}
		for k, v := range extra {
			res[k] = v
		}
		if s.CLIState != nil {
			b, _ := json.Marshal(res)
			_ = s.CLIState.UpsertPublishJob(context.WithoutCancel(ctx), store.CLIPublishJob{
				ID:         jobID,
				AccountID:  acc.ID,
				Mode:       "targeted",
				Status:     status,
				ResultJSON: string(b),
			})
		}
		return res
	}

	strmTasks, err := s.Strm.ListTasks(ctx)
	if err != nil {
		record("定位 STRM 任务", "failed", err.Error())
		return persist("failed", nil), nil
	}

	var targets []publishTarget
	for _, m := range moves {
		t := matchStrmTask(strmTasks, acc.ID, m.Dst)
		if t == nil {
			record("定位 STRM 任务", "failed", m.Dst+" 不在任何 STRM 任务范围内")
			continue
		}
		targets = append(targets, publishTarget{src: m.Src, dst: m.Dst, task: t})
	}
	if len(targets) == 0 {
		return persist("failed", nil), nil
	}

	// Step 1: STRM generation (synchronous, fast)
	if p.SkipStrm {
		record("生成 STRM", "skipped", "--skip-strm")
	} else {
		s.publishGenerateStrm(ctx, acc, targets, strmTasks, record, time.Duration(p.Timeout)*time.Second)
	}

	runTail := func(tailCtx context.Context, tailSteps *[]publishStep) {
		tailRecord := func(step, status, detail string) {
			*tailSteps = append(*tailSteps, publishStep{Step: step, Status: status, Detail: detail})
		}
		if p.SkipScrape {
			tailRecord("生成本地元数据", "skipped", "--skip-scrape")
		} else {
			deadline := time.Now().Add(time.Duration(p.Timeout) * time.Second)
			s.publishScrapeWorks(tailCtx, targets, tailRecord, deadline)
		}

		if p.SkipEmby {
			tailRecord("刷新 Emby 媒体库", "skipped", "--skip-emby")
			return
		}
		s.publishRefreshEmby(tailCtx, paths, p.Library, p.ConfigID, tailRecord)
	}

	if p.Detach {
		record("刮元数据并刷 Emby", "detached", "服务端后台任务 "+jobID)
		res := persist("running", map[string]any{"detached": map[string]any{"job_id": jobID}})
		bgSteps := append([]publishStep{}, steps...)
		go func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), time.Duration(p.Timeout)*time.Second)
			defer cancel()
			runTail(bgCtx, &bgSteps)
			failed := 0
			for _, st := range bgSteps {
				if st.Status == "failed" {
					failed++
				}
			}
			finalStatus := "done"
			if failed > 0 {
				finalStatus = "failed"
			}
			out := map[string]any{
				"job_id": jobID,
				"mode":   "targeted",
				"status": finalStatus,
				"paths":  paths,
				"steps":  bgSteps,
				"failed": failed,
			}
			if s.CLIState != nil {
				b, _ := json.Marshal(out)
				_ = s.CLIState.UpsertPublishJob(context.Background(), store.CLIPublishJob{
					ID:         jobID,
					AccountID:  acc.ID,
					Mode:       "targeted",
					Status:     finalStatus,
					ResultJSON: string(b),
				})
			}
		}()
		return res, nil
	}

	runTail(ctx, &steps)
	finalStatus := "done"
	for _, st := range steps {
		if st.Status == "failed" {
			finalStatus = "failed"
			break
		}
	}
	return persist(finalStatus, nil), nil
}

func matchStrmTask(tasks []*domain.StrmTask, accountID int64, p string) *domain.StrmTask {
	norm := normalizePath(p)
	var best *domain.StrmTask
	bestLen := -1
	for _, t := range tasks {
		if t == nil || (accountID > 0 && t.AccountID != accountID) {
			continue
		}
		root := normalizePath(t.Path)
		if root == "/" || norm == root || strings.HasPrefix(norm, root+"/") {
			if len(root) > bestLen {
				bestLen = len(root)
				best = t
			}
		}
	}
	return best
}

func relativeToRoot(p, root string) string {
	normP := normalizePath(p)
	normR := normalizePath(root)
	if normR == "/" {
		return strings.Trim(normP, "/")
	}
	return strings.Trim(strings.TrimPrefix(normP, normR), "/")
}

func (s *Service) publishGenerateStrm(
	ctx context.Context,
	acc *domain.Account,
	targets []publishTarget,
	allTasks []*domain.StrmTask,
	record func(string, string, string),
	timeout time.Duration,
) {
	type dirJob struct {
		id    string
		items []domain.FileItem
		task  *domain.StrmTask
	}
	rescan := map[int64]*domain.StrmTask{}
	dirs := map[string]dirJob{}
	refreshedParents := map[string]bool{}

	lookupFresh := func(p string) *Resolved {
		parent, name := splitParent(p)
		if name == "" {
			res, err := s.tryResolve(ctx, acc, p, true)
			if err != nil {
				return nil
			}
			return res
		}
		holder, err := s.tryResolve(ctx, acc, parent, false)
		if err != nil || holder == nil {
			return nil
		}
		force := !refreshedParents[parent]
		items, err := s.Files.List(ctx, acc.ID, holder.ID, force)
		if err != nil {
			return nil
		}
		refreshedParents[parent] = true
		for i := range items {
			if items[i].Name == name {
				cp := items[i]
				return &Resolved{ID: cp.ID, Path: normalizePath(p), ParentID: holder.ID, IsDir: cp.IsDir, Item: &cp}
			}
		}
		return nil
	}

	for _, t := range targets {
		landed := lookupFresh(t.dst)
		if landed == nil {
			record("生成 STRM", "failed", "落点不存在："+t.dst)
			continue
		}
		var srcTask *domain.StrmTask
		if t.src != "" {
			srcTask = matchStrmTask(allTasks, acc.ID, t.src)
		}
		if landed.IsDir {
			if srcTask != nil {
				rescan[srcTask.ID] = srcTask
			}
			for _, md := range s.collectMediaDirs(ctx, acc.ID, landed) {
				if _, exists := dirs[md.path]; !exists {
					dirs[md.path] = dirJob{id: md.id, items: md.items, task: t.task}
				}
			}
		} else {
			parent, _ := splitParent(t.dst)
			if _, exists := dirs[parent]; !exists {
				if holder := lookupFresh(parent); holder != nil {
					dirs[parent] = dirJob{id: holder.ID, task: t.task}
				}
			}
			if srcTask != nil {
				srcParent, _ := splitParent(t.src)
				if _, exists := dirs[srcParent]; !exists {
					if holder := lookupFresh(srcParent); holder != nil {
						dirs[srcParent] = dirJob{id: holder.ID, task: srcTask}
					}
				}
			}
		}
	}

	dirPaths := make([]string, 0, len(dirs))
	for dp := range dirs {
		dirPaths = append(dirPaths, dp)
	}
	sort.Strings(dirPaths)

	var created int64
	doneDirs := 0
	for _, dp := range dirPaths {
		job := dirs[dp]
		if _, full := rescan[job.task.ID]; full {
			continue
		}
		items := job.items
		if items == nil {
			var err error
			items, err = s.Files.List(ctx, acc.ID, job.id, !refreshedParents[dp])
			if err != nil {
				record("生成 STRM", "failed", dp+"："+err.Error())
				continue
			}
		}
		res, err := s.Strm.GenerateCurrentDirectory(ctx, acc.ID, job.id, dp, pathSegments(dp), toCurrentDirEntries(items))
		if err != nil {
			record("生成 STRM", "failed", dp+"："+err.Error())
			continue
		}
		if res.MatchedTaskID == 0 {
			record("生成 STRM", "failed", dp+"：目录不在任何 STRM 任务范围内")
			continue
		}
		doneDirs++
		created += res.Created
	}
	if doneDirs > 0 {
		record("生成 STRM", "done", fmt.Sprintf("%d 个目录，新建 %d 个 .strm", doneDirs, created))
	}

	// Fallback whole-task scan for directories moved/renamed inside a library.
	for taskID, task := range rescan {
		// In v1.0.0, enhanced 115 tree scan reads live inventory directly without cache-retention snapshots.
		if !s.Strm.DirCacheEnabled() {
			s.Files.InvalidateDirectoryCaches(acc.ID)
			if s.CacheRetention != nil {
				if cfgs, err := s.CacheRetention.ListTasks(ctx); err == nil {
					for _, cfg := range cfgs {
						if cfg.AccountID == acc.ID && normalizePath(cfg.Path) == normalizePath(task.Path) {
							st, detail := s.refreshCacheAndWait(ctx, cfg.ID, timeout)
							record("刷新目录缓存", st, detail)
							break
						}
					}
				}
			}
		}
		st, detail := s.runStrmAndWait(ctx, taskID, timeout)
		record("扫描生成 STRM", st, detail+"；有目录在库内搬家或改名，整库扫描以清理旧 STRM")
	}
}

type mediaDirInfo struct {
	path  string
	id    string
	items []domain.FileItem
}

func (s *Service) collectMediaDirs(ctx context.Context, accountID int64, root *Resolved) []mediaDirInfo {
	type frame struct {
		path  string
		id    string
		depth int
	}
	stack := []frame{{path: root.Path, id: root.ID, depth: 0}}
	var out []mediaDirInfo
	for len(stack) > 0 {
		f := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		items, err := s.Files.List(ctx, accountID, f.id, true)
		if err != nil {
			continue
		}
		hasFile := false
		for _, it := range items {
			if !it.IsDir {
				hasFile = true
			} else if f.depth+1 < publishMediaDirDepth {
				stack = append(stack, frame{path: joinPath(f.path, it.Name), id: it.ID, depth: f.depth + 1})
			}
		}
		if hasFile {
			out = append(out, mediaDirInfo{path: f.path, id: f.id, items: items})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out
}

func pickScrapeWorks(items []strmscrape.Item, rel string) []strmscrape.Item {
	rel = strings.Trim(rel, "/")
	if rel == "" {
		return nil
	}
	var bestAncestor *strmscrape.Item
	for i := range items {
		rd := strings.Trim(items[i].RelDir, "/")
		if rd == "" {
			continue
		}
		if rel == rd || strings.HasPrefix(rel, rd+"/") {
			if bestAncestor == nil || len(rd) > len(strings.Trim(bestAncestor.RelDir, "/")) {
				cp := items[i]
				bestAncestor = &cp
			}
		}
	}
	if bestAncestor != nil {
		return []strmscrape.Item{*bestAncestor}
	}
	var children []strmscrape.Item
	for _, it := range items {
		rd := strings.Trim(it.RelDir, "/")
		if strings.HasPrefix(rd, rel+"/") {
			children = append(children, it)
		}
	}
	return children
}

func (s *Service) publishScrapeWorks(
	ctx context.Context,
	targets []publishTarget,
	record func(string, string, string),
	deadline time.Time,
) {
	if s.StrmScrape == nil {
		record("生成本地元数据", "skipped", "刮削服务未就绪")
		return
	}
	type group struct {
		task *domain.StrmTask
		dsts []string
	}
	byTask := map[int64]*group{}
	var taskIDs []int64
	for _, t := range targets {
		g, ok := byTask[t.task.ID]
		if !ok {
			g = &group{task: t.task}
			byTask[t.task.ID] = g
			taskIDs = append(taskIDs, t.task.ID)
		}
		g.dsts = append(g.dsts, t.dst)
	}
	sort.Slice(taskIDs, func(i, j int) bool { return taskIDs[i] < taskIDs[j] })

	for _, tid := range taskIDs {
		g := byTask[tid]
		if err := s.StrmScrape.RebuildIndex(ctx, tid); err != nil {
			record("生成本地元数据", "failed", fmt.Sprintf("任务 %d 重建索引失败：%s", tid, err))
			continue
		}
		works := map[string]strmscrape.Item{}
		for _, dst := range g.dsts {
			rel := relativeToRoot(dst, g.task.Path)
			if rel == "" {
				continue
			}
			kw := strings.SplitN(rel, "/", 2)[0]
			list, err := s.StrmScrape.ListItems(ctx, tid, strmscrape.ItemListQuery{Keyword: kw, Limit: 200})
			if err != nil {
				record("生成本地元数据", "failed", fmt.Sprintf("任务 %d 查询作品失败：%s", tid, err))
				continue
			}
			for _, w := range pickScrapeWorks(list.Items, rel) {
				works[w.ID] = w
			}
		}
		if len(works) == 0 {
			st, detail := s.scrapeWholeTaskAndWait(ctx, tid, deadline)
			record("生成本地元数据", st, fmt.Sprintf("任务 %d 对不上作品，整库刮削：%s", tid, detail))
			continue
		}
		workIDs := make([]string, 0, len(works))
		for wid := range works {
			workIDs = append(workIDs, wid)
		}
		sort.Strings(workIDs)
		for _, wid := range workIDs {
			w := works[wid]
			st, detail := s.scrapeSingleWorkAndWait(ctx, tid, w, deadline)
			record("生成本地元数据", st, fmt.Sprintf("%s：%s", firstNonEmpty(w.RelDir, w.Title), detail))
		}
	}
}

func (s *Service) waitScrapeIdle(ctx context.Context, deadline time.Time) strmscrape.Progress {
	prog := s.StrmScrape.GetProgress()
	for prog.Running && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return prog
		case <-time.After(2 * time.Second):
		}
		prog = s.StrmScrape.GetProgress()
	}
	return prog
}

func scrapeOutcome(p strmscrape.Progress) (string, string) {
	if p.Running {
		return "failed", "等待超时，刮削仍在 LitePan 后台进行"
	}
	msg := p.Message
	if p.Error != "" {
		return "failed", p.Error
	}
	if p.Failed > 0 {
		return "failed", firstNonEmpty(msg, fmt.Sprintf("失败 %d 项", p.Failed))
	}
	return "done", firstNonEmpty(msg, "完成")
}

func (s *Service) scrapeSingleWorkAndWait(ctx context.Context, taskID int64, work strmscrape.Item, deadline time.Time) (string, string) {
	if s.waitScrapeIdle(ctx, deadline).Running {
		return "failed", "另一次刮削一直没结束"
	}
	var err error
	if work.HasNFO {
		// Existing NFO present -> standard Rescrape (respects missing_only write mode).
		_, _, err = s.StrmScrape.Rescrape(ctx, strmscrape.RescrapeRequest{
			StrmTaskID: taskID,
			ItemID:     work.ID,
		})
	} else if strings.TrimSpace(work.TMDBID) != "" {
		// New show without NFO yet, but folder carries {tmdb-xxx}: use single-work Rematch directly
		// instead of failing Rescrape or triggering a whole-library scrape!
		mediaType := work.MediaType
		if mediaType == "" {
			mediaType = strmscrape.MediaTypeTV
		}
		_, _, err = s.StrmScrape.Rematch(ctx, strmscrape.RematchRequest{
			StrmTaskID: taskID,
			ItemID:     work.ID,
			TMDBID:     work.TMDBID,
			MediaType:  mediaType,
		})
	} else {
		return s.scrapeWholeTaskAndWait(ctx, taskID, deadline)
	}
	if err != nil {
		return "failed", err.Error()
	}
	return scrapeOutcome(s.waitScrapeIdle(ctx, deadline))
}

func (s *Service) scrapeWholeTaskAndWait(ctx context.Context, taskID int64, deadline time.Time) (string, string) {
	if s.waitScrapeIdle(ctx, deadline).Running {
		return "failed", "另一次刮削一直没结束"
	}
	if err := s.StrmScrape.RunAsync(ctx, strmscrape.RunRequest{StrmTaskID: taskID}); err != nil {
		return "failed", err.Error()
	}
	return scrapeOutcome(s.waitScrapeIdle(ctx, deadline))
}

func (s *Service) publishRefreshEmby(ctx context.Context, paths []string, explicitLib, explicitCfg string, record func(string, string, string)) {
	if s.EmbyProxy == nil {
		record("刷新 Emby 媒体库", "skipped", "Emby 服务未就绪")
		return
	}
	type target struct {
		libraryID string
		configID  string
	}
	var targets []target
	if strings.TrimSpace(explicitLib) != "" {
		targets = append(targets, target{libraryID: strings.TrimSpace(explicitLib), configID: strings.TrimSpace(explicitCfg)})
	} else if bindings, err := s.listEmbyBindings(ctx); err == nil && len(bindings) > 0 {
		seen := map[target]bool{}
		for _, p := range paths {
			if b := matchEmbyBinding(bindings, p); b != nil {
				t := target{libraryID: b.LibraryID, configID: firstNonEmpty(explicitCfg, b.ConfigID)}
				if !seen[t] {
					seen[t] = true
					targets = append(targets, t)
				}
			}
		}
	}
	if len(targets) == 0 {
		targets = append(targets, target{configID: strings.TrimSpace(explicitCfg)})
	}
	for _, t := range targets {
		req, err := buildEmbyRefreshRequest(t.libraryID, "", t.configID)
		if err != nil {
			record("刷新 Emby 媒体库", "failed", err.Error())
			continue
		}
		if _, err := s.EmbyProxy.RefreshLibrary(ctx, req); err != nil {
			record("刷新 Emby 媒体库", "failed", err.Error())
			continue
		}
		detail := t.libraryID
		if detail == "" {
			detail = "全部媒体库"
		}
		record("刷新 Emby 媒体库", "done", detail)
	}
}

func (s *Service) refreshCacheAndWait(ctx context.Context, configID int64, timeout time.Duration) (string, string) {
	if s.CacheRetention == nil {
		return "skipped", "缓存保持服务未就绪"
	}
	res := s.CacheRetention.RunNow(ctx, configID)
	if res.State == "too_soon" {
		return "skipped", fmt.Sprintf("受 TTL 节流，还需 %d 秒", res.RetryAfterSeconds)
	}
	if res.State == "cache_disabled" {
		return "skipped", res.Message()
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !s.CacheRetention.IsExecuting(configID) && !s.CacheRetention.IsPending(configID) {
			return "done", fmt.Sprintf("任务 %d 完成", configID)
		}
		select {
		case <-ctx.Done():
			return "failed", "等待缓存任务被取消"
		case <-time.After(2 * time.Second):
		}
	}
	return "failed", fmt.Sprintf("等待缓存任务 %d 超时", configID)
}

func (s *Service) runStrmAndWait(ctx context.Context, taskID int64, timeout time.Duration) (string, string) {
	if s.Strm == nil {
		return "failed", "STRM 服务未就绪"
	}
	if _, err := s.Strm.RunTaskNow(ctx, taskID, domain.StrmRunModeAuto, domain.StrmRunManual); err != nil {
		return "failed", err.Error()
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return "failed", "等待 STRM 扫描被取消"
		case <-time.After(2 * time.Second):
		}
		task, err := s.Strm.GetTask(ctx, taskID)
		if err != nil {
			return "failed", err.Error()
		}
		meta := s.Strm.TaskListMeta(task.ID, task.Status)
		if !meta.IsScanning && task.Status != "running" {
			st := task.LastScanStatus
			if st == "failed" || st == "protected" || st == "partial" || st == "stopped" || st == "error" {
				return "failed", fmt.Sprintf("任务 %d 状态 %s，%s", taskID, st, task.ErrorMessage)
			}
			return "done", fmt.Sprintf("任务 %d，状态 %s", taskID, firstNonEmpty(st, "success"))
		}
	}
	return "failed", fmt.Sprintf("等待 STRM 任务 %d 超时", taskID)
}

func (s *Service) taskPipeline(ctx context.Context, r Request) (any, error) {
	var p pipelineParams
	_ = decodeParams(r.Params, &p)
	cliCfg := s.loadCLIConfig(ctx)
	if p.CacheConfigID <= 0 {
		p.CacheConfigID = cliCfg.PipelineCacheConfig
	}
	if p.StrmTaskID <= 0 {
		p.StrmTaskID = cliCfg.PipelineStrmTask
	}
	if p.Library == "" {
		p.Library = cliCfg.PipelineEmbyLibrary
	}
	if p.Timeout <= 0 {
		p.Timeout = 900
	}
	timeout := time.Duration(p.Timeout) * time.Second
	steps := make([]publishStep, 0)
	record := func(step, status, detail string) {
		steps = append(steps, publishStep{Step: step, Status: status, Detail: detail})
	}

	if p.CacheConfigID > 0 {
		st, detail := s.refreshCacheAndWait(ctx, p.CacheConfigID, timeout)
		record("刷新目录缓存", st, detail)
	} else {
		record("刷新目录缓存", "skipped", "未指定 --cache-config")
	}

	if p.StrmTaskID > 0 {
		st, detail := s.runStrmAndWait(ctx, p.StrmTaskID, timeout)
		record("扫描生成 STRM", st, detail)
	} else {
		record("扫描生成 STRM", "skipped", "未指定 --strm-task")
	}

	if p.SkipScrape {
		record("生成本地元数据", "skipped", "--skip-scrape")
	} else if p.StrmTaskID <= 0 {
		record("生成本地元数据", "skipped", "未指定 --strm-task")
	} else if s.StrmScrape == nil {
		record("生成本地元数据", "skipped", "刮削服务未就绪")
	} else {
		st, detail := s.scrapeWholeTaskAndWait(ctx, p.StrmTaskID, time.Now().Add(timeout))
		record("生成本地元数据", st, detail)
	}

	if p.SkipEmby {
		record("刷新 Emby 媒体库", "skipped", "--skip-emby")
	} else {
		s.publishRefreshEmby(ctx, nil, p.Library, p.ConfigID, record)
	}

	failed := 0
	for _, st := range steps {
		if st.Status == "failed" {
			failed++
		}
	}
	jobID := newShortID("pipe")
	status := "done"
	if failed > 0 {
		status = "failed"
	}
	out := map[string]any{"job_id": jobID, "mode": "pipeline", "status": status, "steps": steps, "failed": failed}
	if s.CLIState != nil {
		b, _ := json.Marshal(out)
		_ = s.CLIState.UpsertPublishJob(context.WithoutCancel(ctx), store.CLIPublishJob{
			ID:         jobID,
			AccountID:  r.Account,
			Mode:       "pipeline",
			Status:     status,
			ResultJSON: string(b),
		})
	}
	return out, nil
}
