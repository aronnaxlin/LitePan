package builtin

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"

	"litepan/internal/domain"
	"litepan/internal/store"
)

func normalizePath(p string) string {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	if p == "" || p == "/" {
		return "/"
	}
	cleaned := path.Clean("/" + strings.TrimPrefix(p, "/"))
	if cleaned == "." {
		return "/"
	}
	return cleaned
}

func splitParent(p string) (parent, name string) {
	norm := normalizePath(p)
	if norm == "/" {
		return "/", ""
	}
	idx := strings.LastIndexByte(norm, '/')
	if idx <= 0 {
		return "/", norm[1:]
	}
	return norm[:idx], norm[idx+1:]
}

func joinPath(base, name string) string {
	name = strings.Trim(strings.TrimSpace(name), "/")
	norm := normalizePath(base)
	if name == "" {
		return norm
	}
	if norm == "/" {
		return "/" + name
	}
	return norm + "/" + name
}

func pathSegments(p string) []string {
	norm := normalizePath(p)
	if norm == "/" {
		return nil
	}
	return strings.Split(strings.TrimPrefix(norm, "/"), "/")
}

type Resolved struct {
	ID       string
	Path     string
	ParentID string
	IsDir    bool
	Item     *domain.FileItem
}

func (s *Service) accountRoot(acc *domain.Account) (string, error) {
	if acc == nil {
		return "", errors.New("账号不存在")
	}
	var cfg struct {
		Root string `json:"root_folder_id"`
	}
	if acc.DriverType == "115_open" {
		if acc.Config != "" && json.Unmarshal([]byte(acc.Config), &cfg) != nil {
			return "", errors.New("账号根目录配置无效")
		}
		if cfg.Root == "" {
			return "0", nil
		}
		return cfg.Root, nil
	}
	if acc.Config != "" {
		_ = json.Unmarshal([]byte(acc.Config), &cfg)
	}
	return cfg.Root, nil
}

func (s *Service) activeAccount(ctx context.Context, id int64) (*domain.Account, error) {
	if s.Store == nil {
		return nil, errors.New("账号存储未就绪")
	}
	acc, err := s.Store.Accounts.Get(ctx, id)
	if err != nil || !acc.IsActive {
		return nil, errors.New("账号不存在或已禁用")
	}
	return acc, nil
}

func (s *Service) resolvePath(ctx context.Context, acc *domain.Account, rawPath string, refresh bool) (*Resolved, error) {
	if s.Files == nil {
		return nil, errors.New("文件服务未就绪")
	}
	rootID, err := s.accountRoot(acc)
	if err != nil {
		return nil, err
	}
	norm := normalizePath(rawPath)
	if norm == "/" {
		return &Resolved{ID: rootID, Path: "/", IsDir: true}, nil
	}
	parts := pathSegments(norm)
	parentID := rootID
	var last domain.FileItem
	var lastParent string
	for i, seg := range parts {
		items, err := s.Files.List(ctx, acc.ID, parentID, refresh)
		if err != nil {
			return nil, fmt.Errorf("无法读取目录：%w", err)
		}
		matched, err := matchExactName(items, seg)
		if err != nil {
			return nil, err
		}
		if matched == nil && !refresh {
			items, err = s.Files.List(ctx, acc.ID, parentID, true)
			if err != nil {
				return nil, fmt.Errorf("无法读取目录：%w", err)
			}
			matched, err = matchExactName(items, seg)
			if err != nil {
				return nil, err
			}
		}
		if matched == nil {
			return nil, fmt.Errorf("路径不存在：/%s", strings.Join(parts[:i+1], "/"))
		}
		if i < len(parts)-1 && !matched.IsDir {
			return nil, fmt.Errorf("路径不是目录：/%s", strings.Join(parts[:i+1], "/"))
		}
		lastParent = parentID
		last = *matched
		parentID = matched.ID
	}
	return &Resolved{
		ID:       last.ID,
		Path:     norm,
		ParentID: lastParent,
		IsDir:    last.IsDir,
		Item:     &last,
	}, nil
}

func (s *Service) tryResolve(ctx context.Context, acc *domain.Account, rawPath string, refresh bool) (*Resolved, error) {
	res, err := s.resolvePath(ctx, acc, rawPath, refresh)
	if err != nil {
		if strings.HasPrefix(err.Error(), "路径不存在：") {
			return nil, nil
		}
		return nil, err
	}
	return res, nil
}

func matchExactName(items []domain.FileItem, name string) (*domain.FileItem, error) {
	var matched *domain.FileItem
	for i := range items {
		if items[i].Name != name {
			continue
		}
		if matched != nil {
			return nil, fmt.Errorf("路径存在同名项目：%s", name)
		}
		cp := items[i]
		matched = &cp
	}
	return matched, nil
}

func (s *Service) ensureDir(ctx context.Context, acc *domain.Account, rawPath string) (*Resolved, []string, error) {
	if s.Files == nil {
		return nil, nil, errors.New("文件服务未就绪")
	}
	rootID, err := s.accountRoot(acc)
	if err != nil {
		return nil, nil, err
	}
	norm := normalizePath(rawPath)
	if norm == "/" {
		return &Resolved{ID: rootID, Path: "/", IsDir: true}, nil, nil
	}
	parts := pathSegments(norm)
	parentID := rootID
	curPath := "/"
	var created []string
	var lastParent string
	var lastItem *domain.FileItem
	for _, seg := range parts {
		nextPath := joinPath(curPath, seg)
		items, err := s.Files.List(ctx, acc.ID, parentID, false)
		if err != nil {
			return nil, created, err
		}
		matched, err := matchExactName(items, seg)
		if err != nil {
			return nil, created, err
		}
		if matched == nil {
			items, err = s.Files.List(ctx, acc.ID, parentID, true)
			if err != nil {
				return nil, created, err
			}
			matched, err = matchExactName(items, seg)
			if err != nil {
				return nil, created, err
			}
		}
		if matched != nil {
			if !matched.IsDir {
				return nil, created, fmt.Errorf("目标路径存在同名文件：%s", nextPath)
			}
			lastParent = parentID
			lastItem = matched
			parentID = matched.ID
			curPath = nextPath
			continue
		}
		folder, err := s.Files.CreateFolder(ctx, acc.ID, parentID, seg)
		if err != nil {
			return nil, created, fmt.Errorf("创建目录 %s 失败：%w", nextPath, err)
		}
		created = append(created, nextPath)
		id := ""
		if folder != nil {
			id = folder.ID
		}
		if verified, verr := s.waitForName(ctx, acc.ID, parentID, seg); verr == nil && verified != nil {
			folder = verified
			id = verified.ID
		}
		if id == "" {
			return nil, created, fmt.Errorf("创建目录 %s 后未获取到目录 ID", nextPath)
		}
		lastParent = parentID
		lastItem = folder
		parentID = id
		curPath = nextPath
	}
	return &Resolved{ID: parentID, Path: norm, ParentID: lastParent, IsDir: true, Item: lastItem}, created, nil
}

type WalkEntry struct {
	Parent string `json:"parent"`
	Path   string `json:"path"`
	Item
}

func (s *Service) walkDir(ctx context.Context, acc *domain.Account, rawPath string, maxDepth int, refresh bool) ([]WalkEntry, error) {
	if maxDepth < 1 {
		maxDepth = 1
	}
	root, err := s.resolvePath(ctx, acc, rawPath, refresh)
	if err != nil {
		return nil, err
	}
	if !root.IsDir {
		return nil, fmt.Errorf("不是目录：%s", root.Path)
	}
	type frame struct {
		path  string
		id    string
		depth int
	}
	stack := []frame{{path: root.Path, id: root.ID, depth: 1}}
	var out []WalkEntry
	for len(stack) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		f := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		entries, err := s.Files.List(ctx, acc.ID, f.id, refresh)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			p := joinPath(f.path, e.Name)
			out = append(out, WalkEntry{
				Parent: f.path,
				Path:   p,
				Item:   domainFileToItem(e),
			})
			if e.IsDir && f.depth < maxDepth {
				stack = append(stack, frame{path: p, id: e.ID, depth: f.depth + 1})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

func domainFileToItem(e domain.FileItem) Item {
	item := Item{ID: e.ID, Name: e.Name, Size: e.Size, IsDir: e.IsDir}
	if !e.ModTime.IsZero() {
		item.ModTime = e.ModTime.Format(time.RFC3339)
	}
	return item
}

func (s *Service) verifyConfig() (attempts int, delay time.Duration) {
	attempts = s.verifyAttempts
	if attempts <= 0 {
		if cfg := s.loadCLIConfig(context.Background()); cfg.VerifyAttempts > 0 {
			attempts = cfg.VerifyAttempts
		}
	}
	if attempts <= 0 {
		attempts = 12
	}
	delay = s.verifyDelay
	if delay <= 0 {
		delay = 800 * time.Millisecond
	}
	return attempts, delay
}

func (s *Service) waitForName(ctx context.Context, accountID int64, parentID, name string) (*domain.FileItem, error) {
	attempts, delay := s.verifyConfig()
	for i := 0; i < attempts; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
			}
		}
		items, err := s.Files.List(ctx, accountID, parentID, true)
		if err != nil {
			continue
		}
		for j := range items {
			if items[j].Name == name {
				cp := items[j]
				return &cp, nil
			}
		}
	}
	return nil, nil
}

func (s *Service) waitForAbsent(ctx context.Context, accountID int64, parentID, fileID string) bool {
	attempts, delay := s.verifyConfig()
	for i := 0; i < attempts; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(delay):
			}
		}
		items, err := s.Files.List(ctx, accountID, parentID, true)
		if err != nil {
			continue
		}
		found := false
		for _, item := range items {
			if item.ID == fileID {
				found = true
				break
			}
		}
		if !found {
			return true
		}
	}
	return false
}

// ---------- Deterministic Plan & Executor (CLI observes & executes; AI decides) ----------

type Action struct {
	ID        string         `json:"id"`
	Op        string         `json:"op"` // mkdir | relocate | move | rename | trash | rmdir_empty
	Path      string         `json:"path,omitempty"`
	SrcID     string         `json:"src_id,omitempty"`
	SrcPath   string         `json:"src_path,omitempty"`
	DstDir    string         `json:"dst_dir,omitempty"`
	To        string         `json:"to,omitempty"`
	DependsOn []string       `json:"depends_on,omitempty"`
	Reason    string         `json:"reason,omitempty"`
	Metadata  map[string]any `json:"metadata,omitempty"`
}

type Plan struct {
	Version int      `json:"version"`
	Actions []Action `json:"actions"`
}

func (p Plan) Ordered() ([]Action, error) {
	if len(p.Actions) == 0 {
		return nil, nil
	}
	byID := make(map[string]Action, len(p.Actions))
	indeg := make(map[string]int, len(p.Actions))
	dependents := make(map[string][]string, len(p.Actions))
	order := make([]string, 0, len(p.Actions))
	for _, a := range p.Actions {
		if strings.TrimSpace(a.ID) == "" {
			return nil, errors.New("计划中存在缺少 id 的动作")
		}
		if _, dup := byID[a.ID]; dup {
			return nil, fmt.Errorf("计划动作 id 重复：%s", a.ID)
		}
		byID[a.ID] = a
		indeg[a.ID] = 0
		order = append(order, a.ID)
	}
	for _, a := range p.Actions {
		for _, dep := range a.DependsOn {
			if _, ok := byID[dep]; !ok {
				return nil, fmt.Errorf("动作 %s 依赖不存在的动作 %s", a.ID, dep)
			}
			indeg[a.ID]++
			dependents[dep] = append(dependents[dep], a.ID)
		}
	}
	var queue []string
	for _, id := range order {
		if indeg[id] == 0 {
			queue = append(queue, id)
		}
	}
	out := make([]Action, 0, len(p.Actions))
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		out = append(out, byID[id])
		for _, nxt := range dependents[id] {
			indeg[nxt]--
			if indeg[nxt] == 0 {
				queue = append(queue, nxt)
			}
		}
	}
	if len(out) != len(p.Actions) {
		return nil, errors.New("计划存在循环依赖")
	}
	return out, nil
}

type ActionResult struct {
	ID         string         `json:"id"`
	Op         string         `json:"op"`
	Status     string         `json:"status"` // done | skipped | failed | dryrun
	Detail     string         `json:"detail,omitempty"`
	Error      string         `json:"error,omitempty"`
	SrcID      string         `json:"src_id,omitempty"`
	ResolvedID string         `json:"resolved_id,omitempty"`
	FinalPath  string         `json:"final_path,omitempty"`
	Undo       map[string]any `json:"undo,omitempty"`
}

type ApplyReport struct {
	StartedAt  string         `json:"started_at"`
	FinishedAt string         `json:"finished_at"`
	DryRun     bool           `json:"dry_run"`
	Counts     map[string]int `json:"counts"`
	Results    []ActionResult `json:"results"`
}

func (r ApplyReport) OK() bool {
	for _, res := range r.Results {
		if res.Status == "failed" {
			return false
		}
	}
	return true
}

func (r *ApplyReport) finalize() {
	counts := map[string]int{"done": 0, "skipped": 0, "failed": 0, "dryrun": 0, "total": len(r.Results)}
	for _, res := range r.Results {
		counts[res.Status]++
	}
	r.Counts = counts
	r.FinishedAt = time.Now().UTC().Format(time.RFC3339)
}

type ProjectedMove struct {
	ActionID string `json:"action_id"`
	From     string `json:"from"`
	To       string `json:"to"`
}

type ProjectedConflict struct {
	Kind      string   `json:"kind"`
	ActionID  string   `json:"action_id,omitempty"`
	ActionIDs []string `json:"action_ids,omitempty"`
	Path      string   `json:"path,omitempty"`
	Detail    string   `json:"detail"`
}

type Projection struct {
	Moves         []ProjectedMove     `json:"moves"`
	NewDirs       []string            `json:"new_dirs"`
	Vacated       []string            `json:"vacated"`
	Conflicts     []ProjectedConflict `json:"conflicts"`
	ConflictCount int                 `json:"conflict_count"`
}

func (s *Service) simulatePlan(ctx context.Context, acc *domain.Account, plan Plan) (Projection, error) {
	ordered, err := plan.Ordered()
	if err != nil {
		return Projection{}, err
	}
	createdDirs := map[string]bool{}
	landings := map[string][]string{}
	vacated := map[string]bool{}
	moves := []ProjectedMove{}
	conflicts := []ProjectedConflict{}

	dirExists := func(p string) bool {
		norm := normalizePath(p)
		if norm == "/" || createdDirs[norm] {
			return true
		}
		res, _ := s.tryResolve(ctx, acc, norm, false)
		return res != nil
	}

	for _, a := range ordered {
		switch a.Op {
		case "mkdir":
			createdDirs[normalizePath(a.Path)] = true
		case "rmdir_empty":
			p := normalizePath(a.Path)
			var rem int
			for lp := range landings {
				if strings.HasPrefix(lp, p+"/") {
					rem++
				}
			}
			if rem > 0 {
				conflicts = append(conflicts, ProjectedConflict{
					Kind:     "rmdir_not_empty",
					ActionID: a.ID,
					Path:     p,
					Detail:   fmt.Sprintf("计划仍会往该目录放入 %d 个条目", rem),
				})
			}
		case "trash":
			if a.SrcPath != "" {
				vacated[normalizePath(a.SrcPath)] = true
			}
		case "relocate", "move", "rename":
			srcPath := ""
			srcParent, srcName := "", ""
			if a.SrcPath != "" {
				srcPath = normalizePath(a.SrcPath)
				srcParent, srcName = splitParent(srcPath)
			}
			newName := a.To
			if newName == "" {
				newName = srcName
			}
			dstDir := srcParent
			if a.DstDir != "" {
				dstDir = normalizePath(a.DstDir)
			}
			finalPath := dstDir
			if newName != "" {
				finalPath = joinPath(dstDir, newName)
			}
			if newName == "" {
				conflicts = append(conflicts, ProjectedConflict{
					Kind:     "unknown_name",
					ActionID: a.ID,
					Detail:   "既没有 to，也无法从 src_path 推出原名，落点不确定",
				})
				continue
			}
			if dstDir != "" && !dirExists(dstDir) {
				conflicts = append(conflicts, ProjectedConflict{
					Kind:     "missing_target_dir",
					ActionID: a.ID,
					Path:     dstDir,
					Detail:   "目标目录当前不存在，且计划里没有对应的 mkdir",
				})
			}
			landings[finalPath] = append(landings[finalPath], a.ID)
			if srcPath != "" {
				vacated[srcPath] = true
			}
			from := srcPath
			if from == "" {
				from = a.SrcID
			}
			moves = append(moves, ProjectedMove{ActionID: a.ID, From: from, To: finalPath})
		default:
			return Projection{}, fmt.Errorf("不支持的动作类型：%s", a.Op)
		}
	}

	for p, ids := range landings {
		if len(ids) > 1 {
			conflicts = append(conflicts, ProjectedConflict{
				Kind:      "collision",
				Path:      p,
				ActionIDs: ids,
				Detail:    fmt.Sprintf("%d 条 action 落到同一路径，会互相覆盖", len(ids)),
			})
		} else if !vacated[p] {
			if existing, _ := s.tryResolve(ctx, acc, p, false); existing != nil {
				conflicts = append(conflicts, ProjectedConflict{
					Kind:      "occupied",
					Path:      p,
					ActionIDs: ids,
					Detail:    "该路径上已存在条目，且计划不会把它挪走",
				})
			}
		}
	}

	sort.Slice(moves, func(i, j int) bool { return moves[i].To < moves[j].To })
	newDirs := make([]string, 0, len(createdDirs))
	for d := range createdDirs {
		newDirs = append(newDirs, d)
	}
	sort.Strings(newDirs)
	vacatedList := make([]string, 0, len(vacated))
	for v := range vacated {
		vacatedList = append(vacatedList, v)
	}
	sort.Strings(vacatedList)

	return Projection{
		Moves:         moves,
		NewDirs:       newDirs,
		Vacated:       vacatedList,
		Conflicts:     conflicts,
		ConflictCount: len(conflicts),
	}, nil
}

type PlanOptions struct {
	Commit          bool
	Verify          bool
	ContinueOnError bool
	Title           string
}

func (s *Service) executePlan(ctx context.Context, acc *domain.Account, plan Plan, opts PlanOptions) (ApplyReport, Projection, string, error) {
	ordered, err := plan.Ordered()
	if err != nil {
		return ApplyReport{}, Projection{}, "", err
	}
	proj, err := s.simulatePlan(ctx, acc, plan)
	if err != nil {
		return ApplyReport{}, Projection{}, "", err
	}

	report := ApplyReport{
		StartedAt: time.Now().UTC().Format(time.RFC3339),
		DryRun:    !opts.Commit,
		Results:   make([]ActionResult, 0, len(ordered)),
	}
	failedIDs := map[string]bool{}
	pendingVacated := map[string]bool{}

	for _, a := range ordered {
		var blocked []string
		for _, dep := range a.DependsOn {
			if failedIDs[dep] {
				blocked = append(blocked, dep)
			}
		}
		if len(blocked) > 0 {
			failedIDs[a.ID] = true
			report.Results = append(report.Results, ActionResult{
				ID:     a.ID,
				Op:     a.Op,
				Status: "skipped",
				Detail: "上游 " + strings.Join(blocked, ", ") + " 失败，跳过",
			})
			continue
		}

		res := s.execAction(ctx, acc, a, !opts.Commit, opts.Verify, pendingVacated)
		report.Results = append(report.Results, res)
		if res.Status == "failed" {
			failedIDs[a.ID] = true
			if !opts.ContinueOnError {
				break
			}
		}
	}
	report.finalize()

	var journalID string
	if opts.Commit && s.CLIState != nil {
		id, jerr := s.saveJournal(ctx, acc.ID, opts.Title, plan, report)
		if jerr == nil {
			journalID = id
		}
	}
	return report, proj, journalID, nil
}

func (s *Service) execAction(ctx context.Context, acc *domain.Account, a Action, dryRun, verify bool, pendingVacated map[string]bool) ActionResult {
	switch a.Op {
	case "mkdir":
		return s.execMkdir(ctx, acc, a, dryRun)
	case "relocate", "move", "rename":
		return s.execRelocate(ctx, acc, a, dryRun, verify, pendingVacated)
	case "trash":
		return s.execTrash(ctx, acc, a, dryRun, verify, pendingVacated)
	case "rmdir_empty":
		return s.execRmdirEmpty(ctx, acc, a, dryRun, pendingVacated)
	default:
		return ActionResult{ID: a.ID, Op: a.Op, Status: "failed", Error: "不支持的动作：" + a.Op}
	}
}

func (s *Service) execMkdir(ctx context.Context, acc *domain.Account, a Action, dryRun bool) ActionResult {
	norm := normalizePath(a.Path)
	existing, err := s.tryResolve(ctx, acc, norm, false)
	if err != nil {
		return ActionResult{ID: a.ID, Op: a.Op, Status: "failed", Error: err.Error()}
	}
	if existing != nil {
		return ActionResult{ID: a.ID, Op: a.Op, Status: "skipped", Detail: "目录已存在", ResolvedID: existing.ID, FinalPath: norm}
	}
	if dryRun {
		return ActionResult{ID: a.ID, Op: a.Op, Status: "dryrun", Detail: "将创建 " + norm, FinalPath: norm}
	}
	res, _, err := s.ensureDir(ctx, acc, norm)
	if err != nil {
		return ActionResult{ID: a.ID, Op: a.Op, Status: "failed", Error: err.Error()}
	}
	return ActionResult{
		ID:         a.ID,
		Op:         a.Op,
		Status:     "done",
		Detail:     "已创建 " + norm,
		ResolvedID: res.ID,
		FinalPath:  norm,
		Undo:       map[string]any{"op": "trash", "src_id": res.ID, "src_path": norm},
	}
}

func (s *Service) execRelocate(ctx context.Context, acc *domain.Account, a Action, dryRun, verify bool, pendingVacated map[string]bool) ActionResult {
	srcID, srcParentPath, srcParentID, srcName, err := s.resolveSource(ctx, acc, a)
	if err != nil {
		// Check idempotency if source already moved to destination
		if a.SrcPath != "" {
			sp, sn := splitParent(a.SrcPath)
			nn := a.To
			if nn == "" {
				nn = sn
			}
			dd := sp
			if a.DstDir != "" {
				dd = normalizePath(a.DstDir)
			}
			fp := joinPath(dd, nn)
			if existing, e2 := s.tryResolve(ctx, acc, fp, false); e2 == nil && existing != nil {
				return ActionResult{ID: a.ID, Op: a.Op, Status: "skipped", Detail: "已在 " + fp, ResolvedID: existing.ID, FinalPath: fp}
			}
		}
		return ActionResult{ID: a.ID, Op: a.Op, Status: "failed", Error: err.Error()}
	}

	newName := a.To
	if newName == "" {
		newName = srcName
	}
	dstDir := srcParentPath
	if a.DstDir != "" {
		dstDir = normalizePath(a.DstDir)
	}
	finalPath := dstDir
	if newName != "" {
		finalPath = joinPath(dstDir, newName)
	}

	// Idempotent check
	if existing, _ := s.tryResolve(ctx, acc, finalPath, false); existing != nil && existing.ID == srcID {
		return ActionResult{ID: a.ID, Op: a.Op, Status: "skipped", Detail: "已在 " + finalPath, SrcID: srcID, ResolvedID: srcID, FinalPath: finalPath}
	}

	if dryRun {
		if a.SrcPath != "" {
			pendingVacated[normalizePath(a.SrcPath)] = true
		}
		return ActionResult{ID: a.ID, Op: a.Op, Status: "dryrun", Detail: "将归位到 " + finalPath, SrcID: srcID, FinalPath: finalPath}
	}

	currentID := srcID
	var steps []string
	undo := map[string]any{"op": "relocate"}

	// Step 1: rename in place first (before move, since 115 move may change file_id)
	if newName != "" && newName != srcName {
		if err := s.Files.RenameFile(ctx, acc.ID, currentID, newName, srcParentID); err != nil {
			return ActionResult{ID: a.ID, Op: a.Op, Status: "failed", Error: err.Error(), SrcID: srcID}
		}
		if verify && srcParentID != "" {
			renamed, verr := s.waitForName(ctx, acc.ID, srcParentID, newName)
			if verr != nil || renamed == nil {
				return ActionResult{ID: a.ID, Op: a.Op, Status: "failed", Error: fmt.Sprintf("改名后未在源目录看到 %s，网盘可能未生效", newName), SrcID: srcID}
			}
			currentID = renamed.ID
		}
		steps = append(steps, "改名为 "+newName)
		if srcName != "" {
			undo["to"] = srcName
		}
	}

	// Step 2: move to destination directory
	if dstDir != "" && normalizePath(dstDir) != normalizePath(srcParentPath) {
		target, _, err := s.ensureDir(ctx, acc, dstDir)
		if err != nil {
			return ActionResult{ID: a.ID, Op: a.Op, Status: "failed", Error: err.Error(), SrcID: srcID}
		}
		if err := s.Files.MoveFiles(ctx, acc.ID, []string{currentID}, target.ID, srcParentID); err != nil {
			return ActionResult{ID: a.ID, Op: a.Op, Status: "failed", Error: err.Error(), SrcID: srcID}
		}
		if verify {
			moved, verr := s.waitForName(ctx, acc.ID, target.ID, newName)
			if verr != nil || moved == nil {
				return ActionResult{ID: a.ID, Op: a.Op, Status: "failed", Error: fmt.Sprintf("移动后未在 %s 看到 %s，网盘可能未生效", dstDir, newName), SrcID: srcID}
			}
			currentID = moved.ID
		}
		steps = append(steps, "移动到 "+dstDir)
		if srcParentPath != "" {
			undo["dst_dir"] = srcParentPath
		}
	}

	s.Files.InvalidateDirectoryCaches(acc.ID)
	var undoOut map[string]any
	if len(steps) > 0 {
		undo["src_id"] = currentID
		if finalPath != "" {
			undo["src_path"] = finalPath
		}
		undoOut = undo
	}
	detail := strings.Join(steps, "；")
	if detail == "" {
		detail = "无需变更"
	}
	return ActionResult{
		ID:         a.ID,
		Op:         a.Op,
		Status:     "done",
		Detail:     detail,
		SrcID:      srcID,
		ResolvedID: currentID,
		FinalPath:  finalPath,
		Undo:       undoOut,
	}
}

func (s *Service) execTrash(ctx context.Context, acc *domain.Account, a Action, dryRun, verify bool, pendingVacated map[string]bool) ActionResult {
	srcID, _, parentID, _, err := s.resolveSource(ctx, acc, a)
	if err != nil {
		if a.SrcPath != "" && strings.HasPrefix(err.Error(), "路径不存在：") {
			return ActionResult{ID: a.ID, Op: a.Op, Status: "skipped", Detail: "源已不存在"}
		}
		return ActionResult{ID: a.ID, Op: a.Op, Status: "failed", Error: err.Error()}
	}
	if dryRun {
		if a.SrcPath != "" {
			pendingVacated[normalizePath(a.SrcPath)] = true
		}
		target := a.SrcPath
		if target == "" {
			target = srcID
		}
		return ActionResult{ID: a.ID, Op: a.Op, Status: "dryrun", Detail: "将移入回收站 " + target, SrcID: srcID}
	}
	if err := s.Files.DeleteFiles(ctx, acc.ID, []string{srcID}, parentID); err != nil {
		return ActionResult{ID: a.ID, Op: a.Op, Status: "failed", Error: err.Error(), SrcID: srcID}
	}
	if verify && parentID != "" {
		s.waitForAbsent(ctx, acc.ID, parentID, srcID)
	}
	s.Files.InvalidateDirectoryCaches(acc.ID)
	return ActionResult{ID: a.ID, Op: a.Op, Status: "done", Detail: "已移入回收站", SrcID: srcID}
}

func (s *Service) execRmdirEmpty(ctx context.Context, acc *domain.Account, a Action, dryRun bool, pendingVacated map[string]bool) ActionResult {
	norm := normalizePath(a.Path)
	res, err := s.tryResolve(ctx, acc, norm, true)
	if err != nil {
		return ActionResult{ID: a.ID, Op: a.Op, Status: "failed", Error: err.Error()}
	}
	if res == nil {
		return ActionResult{ID: a.ID, Op: a.Op, Status: "skipped", Detail: "目录已不存在"}
	}
	children, err := s.Files.List(ctx, acc.ID, res.ID, true)
	if err != nil {
		return ActionResult{ID: a.ID, Op: a.Op, Status: "failed", Error: err.Error()}
	}
	var remaining []domain.FileItem
	for _, c := range children {
		if dryRun && pendingVacated[joinPath(norm, c.Name)] {
			continue
		}
		remaining = append(remaining, c)
	}
	if len(remaining) > 0 {
		names := make([]string, 0, min(3, len(remaining)))
		for i := 0; i < len(remaining) && i < 3; i++ {
			names = append(names, remaining[i].Name)
		}
		return ActionResult{
			ID:     a.ID,
			Op:     a.Op,
			Status: "skipped",
			Detail: fmt.Sprintf("目录非空（%d 项：%s…），出于安全不删", len(remaining), strings.Join(names, ", ")),
		}
	}
	if dryRun {
		return ActionResult{ID: a.ID, Op: a.Op, Status: "dryrun", Detail: "将删除空目录 " + norm}
	}
	if err := s.Files.DeleteFiles(ctx, acc.ID, []string{res.ID}, res.ParentID); err != nil {
		return ActionResult{ID: a.ID, Op: a.Op, Status: "failed", Error: err.Error()}
	}
	s.Files.InvalidateDirectoryCaches(acc.ID)
	return ActionResult{ID: a.ID, Op: a.Op, Status: "done", Detail: "已删除空目录 " + norm}
}

func (s *Service) resolveSource(ctx context.Context, acc *domain.Account, a Action) (srcID, parentPath, parentID, name string, err error) {
	if a.SrcPath != "" {
		norm := normalizePath(a.SrcPath)
		parentPath, name = splitParent(norm)
		if a.SrcID != "" {
			if p, perr := s.tryResolve(ctx, acc, parentPath, false); perr == nil && p != nil {
				parentID = p.ID
			}
			return a.SrcID, parentPath, parentID, name, nil
		}
		res, rerr := s.resolvePath(ctx, acc, norm, false)
		if rerr != nil {
			return "", "", "", "", rerr
		}
		return res.ID, parentPath, res.ParentID, name, nil
	}
	if a.SrcID != "" {
		return a.SrcID, "", "", "", nil
	}
	return "", "", "", "", fmt.Errorf("%s：既没有 src_id 也没有 src_path，无法定位对象", a.ID)
}

func (s *Service) saveJournal(ctx context.Context, accountID int64, title string, plan Plan, report ApplyReport) (string, error) {
	planBytes, err := json.Marshal(plan)
	if err != nil {
		return "", err
	}
	reportBytes, err := json.Marshal(report)
	if err != nil {
		return "", err
	}
	id := newShortID(time.Now().UTC().Format("20060102-150405"))
	err = s.CLIState.SaveJournal(ctx, store.CLIJournal{
		ID:         id,
		AccountID:  accountID,
		Title:      title,
		PlanJSON:   string(planBytes),
		ReportJSON: string(reportBytes),
		CreatedAt:  time.Now().UTC().Format(time.RFC3339),
	})
	return id, err
}

func buildUndoPlan(report ApplyReport) Plan {
	var actions []Action
	idx := 0
	for i := len(report.Results) - 1; i >= 0; i-- {
		res := report.Results[i]
		if res.Status != "done" || len(res.Undo) == 0 {
			continue
		}
		b, err := json.Marshal(res.Undo)
		if err != nil {
			continue
		}
		var a Action
		if json.Unmarshal(b, &a) != nil {
			continue
		}
		if a.Op == "relocate" && a.DstDir == "" && a.To == "" {
			continue
		}
		idx++
		a.ID = fmt.Sprintf("undo%d", idx)
		if a.Reason == "" {
			a.Reason = "回滚 " + res.ID
		}
		actions = append(actions, a)
	}
	return Plan{Version: 1, Actions: actions}
}

func newShortID(prefix string) string {
	var buf [3]byte
	_, _ = rand.Read(buf[:])
	return prefix + "-" + hex.EncodeToString(buf[:])
}
