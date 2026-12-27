package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"litepan/internal/settings"
	"litepan/internal/upload"
)

// ---------- Server-side upload RPC handlers ----------

type uploadProbeParams struct {
	Dirs []string `json:"dirs"`
	Mode string   `json:"mode"` // probe | require | create
}

type uploadDirProbe struct {
	Path   string   `json:"path"`
	Exists bool     `json:"exists"`
	DirID  string   `json:"dir_id,omitempty"`
	Files  []string `json:"files,omitempty"`
}

func (s *Service) uploadProbe(ctx context.Context, r Request) (any, error) {
	acc, err := s.activeAccount(ctx, r.Account)
	if err != nil {
		return nil, err
	}
	var p uploadProbeParams
	if err := decodeParams(r.Params, &p); err != nil {
		return nil, errors.New("upload probe 参数无效")
	}
	if p.Mode == "" {
		p.Mode = "probe"
	}
	dirsOut := make(map[string]uploadDirProbe, len(p.Dirs))
	var toCreate []string
	seenCreate := map[string]bool{}

	for _, rawDir := range p.Dirs {
		norm := normalizePath(rawDir)
		if _, done := dirsOut[norm]; done {
			continue
		}
		res, err := s.tryResolve(ctx, acc, norm, false)
		if err != nil {
			return nil, err
		}
		if res == nil {
			switch p.Mode {
			case "require":
				return nil, fmt.Errorf("目标目录不存在：%s", norm)
			case "create":
				createdRes, createdList, err := s.ensureDir(ctx, acc, norm)
				if err != nil {
					return nil, err
				}
				for _, c := range createdList {
					if !seenCreate[c] {
						seenCreate[c] = true
						toCreate = append(toCreate, c)
					}
				}
				dirsOut[norm] = uploadDirProbe{Path: norm, Exists: true, DirID: createdRes.ID}
			default:
				if !seenCreate[norm] {
					seenCreate[norm] = true
					toCreate = append(toCreate, norm)
				}
				dirsOut[norm] = uploadDirProbe{Path: norm, Exists: false}
			}
			continue
		}
		if !res.IsDir {
			return nil, fmt.Errorf("目标路径不是目录：%s", norm)
		}
		entries, err := s.Files.List(ctx, acc.ID, res.ID, true)
		if err != nil {
			return nil, err
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name)
		}
		dirsOut[norm] = uploadDirProbe{Path: norm, Exists: true, DirID: res.ID, Files: names}
	}
	sort.Strings(toCreate)
	return map[string]any{"dirs": dirsOut, "dirs_to_create": toCreate}, nil
}

type uploadListParams struct {
	Statuses    []string `json:"statuses,omitempty"`
	Active      bool     `json:"active,omitempty"`
	AllAccounts bool     `json:"all_accounts,omitempty"`
	Limit       int      `json:"limit,omitempty"`
}

func (s *Service) uploadList(ctx context.Context, r Request) (any, error) {
	if s.Uploads == nil {
		return nil, errors.New("上传服务未就绪")
	}
	var p uploadListParams
	_ = decodeParams(r.Params, &p)
	accountID := r.Account
	if p.AllAccounts {
		accountID = 0
	}
	tasks := s.Uploads.List(ctx, accountID)
	want := map[string]bool{}
	for _, st := range p.Statuses {
		want[st] = true
	}
	out := make([]upload.Task, 0, len(tasks))
	for _, t := range tasks {
		if len(want) > 0 && !want[t.Status] {
			continue
		}
		if p.Active && isUploadTerminal(t.Status) {
			continue
		}
		out = append(out, t)
		if p.Limit > 0 && len(out) >= p.Limit {
			break
		}
	}
	return map[string]any{"count": len(out), "tasks": out}, nil
}

type uploadTaskIDsParams struct {
	TaskIDs    []string `json:"task_ids"`
	DeleteFile bool     `json:"delete_file,omitempty"`
}

func (s *Service) uploadPause(ctx context.Context, r Request) (any, error) {
	if s.Uploads == nil {
		return nil, errors.New("上传服务未就绪")
	}
	var p uploadTaskIDsParams
	if err := decodeParams(r.Params, &p); err != nil || len(p.TaskIDs) == 0 {
		return nil, errors.New("请提供上传任务 ID")
	}
	var affected []string
	var errs []map[string]string
	for _, id := range p.TaskIDs {
		if _, ok := s.Uploads.Pause(ctx, id); !ok {
			errs = append(errs, map[string]string{"task_id": id, "error": "上传任务不存在"})
		} else {
			affected = append(affected, id)
		}
	}
	return map[string]any{"success": len(errs) == 0, "affected": affected, "errors": errs}, nil
}

func (s *Service) uploadResume(ctx context.Context, r Request) (any, error) {
	if s.Uploads == nil {
		return nil, errors.New("上传服务未就绪")
	}
	var p uploadTaskIDsParams
	if err := decodeParams(r.Params, &p); err != nil || len(p.TaskIDs) == 0 {
		return nil, errors.New("请提供上传任务 ID")
	}
	var affected []string
	var errs []map[string]string
	for _, id := range p.TaskIDs {
		if _, ok := s.Uploads.Resume(ctx, id); !ok {
			errs = append(errs, map[string]string{"task_id": id, "error": "上传任务不存在"})
		} else {
			affected = append(affected, id)
		}
	}
	return map[string]any{"success": len(errs) == 0, "affected": affected, "errors": errs}, nil
}

func (s *Service) uploadRM(ctx context.Context, r Request) (any, error) {
	if s.Uploads == nil {
		return nil, errors.New("上传服务未就绪")
	}
	var p uploadTaskIDsParams
	if err := decodeParams(r.Params, &p); err != nil || len(p.TaskIDs) == 0 {
		return nil, errors.New("请提供上传任务 ID")
	}
	res := s.Uploads.BatchDelete(ctx, p.TaskIDs, p.DeleteFile, false)
	return map[string]any{
		"success":     len(res.FailedTaskIDs) == 0,
		"deleted":     res.DeletedTaskIDs,
		"delete_file": p.DeleteFile,
		"failed":      res.FailedTaskIDs,
	}, nil
}

type uploadCleanParams struct {
	Statuses    []string `json:"statuses,omitempty"`
	AllAccounts bool     `json:"all_accounts,omitempty"`
}

func (s *Service) uploadClean(ctx context.Context, r Request) (any, error) {
	if s.Uploads == nil {
		return nil, errors.New("上传服务未就绪")
	}
	var p uploadCleanParams
	_ = decodeParams(r.Params, &p)
	statuses := p.Statuses
	if len(statuses) == 0 {
		statuses = []string{upload.StatusSuccess, upload.StatusSkipped, upload.StatusFailed, upload.StatusCanceled}
	}
	want := map[string]bool{}
	for _, st := range statuses {
		want[st] = true
	}
	accountID := r.Account
	if p.AllAccounts {
		accountID = 0
	}
	tasks := s.Uploads.List(ctx, accountID)
	var stale []string
	for _, t := range tasks {
		if want[t.Status] {
			stale = append(stale, t.TaskID)
		}
	}
	if len(stale) > 0 {
		s.Uploads.BatchDelete(ctx, stale, false, false)
	}
	return map[string]any{"success": true, "cleaned": len(stale), "task_ids": stale}, nil
}

type uploadConcurrencyParams struct {
	Value *int `json:"value,omitempty"`
}

func (s *Service) uploadConcurrency(ctx context.Context, r Request) (any, error) {
	const minC, maxC = 1, 5
	var p uploadConcurrencyParams
	_ = decodeParams(r.Params, &p)
	if p.Value != nil {
		if *p.Value < minC || *p.Value > maxC {
			return nil, fmt.Errorf("任务并发数必须是 %d-%d 之间的整数", minC, maxC)
		}
		changed := map[string]string{settings.KeyUploadTaskConcurrency: strconv.Itoa(*p.Value)}
		if s.Settings != nil {
			if err := s.Settings.Update(ctx, changed); err != nil {
				return nil, err
			}
		}
		if s.Uploads != nil {
			s.Uploads.RefreshConcurrencyLimit(ctx)
		}
		if s.OfflineDownloads != nil {
			s.OfflineDownloads.RefreshRuntimeSettings(changed)
		}
	}
	cur := 3
	if s.Settings != nil {
		if v := s.Settings.Int(settings.KeyUploadTaskConcurrency); v >= minC {
			cur = v
		}
	}
	return map[string]any{
		"concurrency":     cur,
		"concurrency_min": minC,
		"concurrency_max": maxC,
	}, nil
}

func isUploadTerminal(status string) bool {
	switch status {
	case upload.StatusSuccess, upload.StatusSkipped, upload.StatusFailed, upload.StatusCanceled:
		return true
	default:
		return false
	}
}

func isUploadOK(status string) bool {
	return status == upload.StatusSuccess || status == upload.StatusSkipped
}

// ---------- Client-side local collection & streaming upload ----------

var (
	junkFiles = map[string]bool{".ds_store": true, ".localized": true, "thumbs.db": true, "desktop.ini": true}
	junkDirs  = map[string]bool{"__macosx": true, ".spotlight-v100": true, ".trashes": true, ".fseventsd": true, "$recycle.bin": true, "system volume information": true}
	reTrash   = regexp.MustCompile(`^\.trash-\d+$`)
)

type localUploadItem struct {
	Local          string `json:"local"`
	DestDir        string `json:"dest_dir"`
	Name           string `json:"name"`
	Dest           string `json:"dest"`
	Size           int64  `json:"size"`
	ParentID       string `json:"parent_id,omitempty"`
	ConflictPolicy string `json:"conflict_policy"`
	Exists         bool   `json:"exists"`
	RenamedFrom    string `json:"renamed_from,omitempty"`
	TaskID         string `json:"task_id,omitempty"`
	Status         string `json:"status,omitempty"`
	Message        string `json:"message,omitempty"`
	Error          string `json:"error,omitempty"`
	Retries        int    `json:"retries,omitempty"`
}

type uploadSkipItem struct {
	Local  string `json:"local"`
	Reason string `json:"reason"`
}

type localUploadBatch struct {
	Uploads      []*localUploadItem
	Skipped      []uploadSkipItem
	DirsToCreate []string
}

func junkReason(rel string) string {
	parts := strings.Split(strings.Trim(rel, "/"), "/")
	if len(parts) == 0 {
		return ""
	}
	for _, p := range parts[:len(parts)-1] {
		low := strings.ToLower(p)
		if junkDirs[low] || reTrash.MatchString(low) {
			return "系统生成目录"
		}
	}
	low := strings.ToLower(parts[len(parts)-1])
	if junkFiles[low] || strings.HasPrefix(low, "._") {
		return "系统生成文件"
	}
	return ""
}

func globMatchesAny(patterns []string, rel string) bool {
	base := path.Base(rel)
	for _, pat := range patterns {
		if ok, _ := path.Match(pat, rel); ok {
			return true
		}
		if ok, _ := path.Match(pat, base); ok {
			return true
		}
	}
	return false
}

func collectLocalUploads(sources []string, dest string, recursive, flat bool, include, exclude []string, keepJunk bool) (*localUploadBatch, error) {
	batch := &localUploadBatch{}
	seenDest := map[string]bool{}
	destNorm := normalizePath(dest)

	addFile := func(localPath, remoteRel, rel string, size int64) {
		if !keepJunk {
			if reason := junkReason(rel); reason != "" {
				batch.Skipped = append(batch.Skipped, uploadSkipItem{Local: localPath, Reason: reason + "，已跳过"})
				return
			}
		}
		if len(include) > 0 && !globMatchesAny(include, rel) {
			batch.Skipped = append(batch.Skipped, uploadSkipItem{Local: localPath, Reason: "未匹配 --include"})
			return
		}
		if len(exclude) > 0 && globMatchesAny(exclude, rel) {
			batch.Skipped = append(batch.Skipped, uploadSkipItem{Local: localPath, Reason: "命中 --exclude"})
			return
		}
		var subDir, name string
		if flat {
			name = path.Base(remoteRel)
		} else {
			subDir, name = splitParent("/" + strings.TrimPrefix(remoteRel, "/"))
			if subDir == "/" {
				subDir = ""
			}
		}
		targetDir := destNorm
		if subDir != "" {
			targetDir = joinPath(destNorm, strings.TrimPrefix(subDir, "/"))
		}
		full := joinPath(targetDir, name)
		if seenDest[full] {
			batch.Skipped = append(batch.Skipped, uploadSkipItem{Local: localPath, Reason: "与同批其他文件落点冲突：" + full})
			return
		}
		seenDest[full] = true
		batch.Uploads = append(batch.Uploads, &localUploadItem{
			Local:   localPath,
			DestDir: targetDir,
			Name:    name,
			Dest:    full,
			Size:    size,
		})
	}

	for _, raw := range sources {
		info, err := os.Stat(raw)
		if err != nil {
			return nil, fmt.Errorf("本地路径不存在：%s", raw)
		}
		if info.IsDir() {
			if !recursive {
				return nil, fmt.Errorf("%s 是目录，要递归上传请加 -r", raw)
			}
			baseName := filepath.Base(filepath.Clean(raw))
			var files []string
			err := filepath.WalkDir(raw, func(p string, d fs.DirEntry, werr error) error {
				if werr != nil {
					return werr
				}
				if !d.IsDir() {
					files = append(files, p)
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
			sort.Strings(files)
			if len(files) == 0 {
				batch.Skipped = append(batch.Skipped, uploadSkipItem{Local: raw, Reason: "空目录"})
				continue
			}
			for _, fp := range files {
				fi, serr := os.Stat(fp)
				if serr != nil {
					continue
				}
				rel, _ := filepath.Rel(raw, fp)
				rel = filepath.ToSlash(rel)
				addFile(fp, baseName+"/"+rel, rel, fi.Size())
			}
		} else {
			name := filepath.Base(raw)
			addFile(raw, name, name, info.Size())
		}
	}
	return batch, nil
}

func pickFreeUploadName(name string, occupied map[string]bool) string {
	if !occupied[name] {
		return name
	}
	stem, ext := splitExt(name)
	for n := 1; ; n++ {
		cand := fmt.Sprintf("%s (%d)%s", stem, n, ext)
		if !occupied[cand] {
			return cand
		}
	}
}

type uploadAddOpts struct {
	Sources    []string
	Dest       string
	Recursive  bool
	Flat       bool
	Name       string
	OnConflict string
	Include    []string
	Exclude    []string
	KeepJunk   bool
	NoCreate   bool
	Commit     bool
	NoWait     bool
	Timeout    float64
	Interval   float64
	Retry      int
}

func runUploadAddClient(dir, host string, account int64, opts uploadAddOpts, jsonMode, quiet bool) (map[string]any, error) {
	if opts.OnConflict == "" {
		opts.OnConflict = "overwrite"
	}
	if opts.OnConflict != "overwrite" && opts.OnConflict != "skip" && opts.OnConflict != "rename" {
		return nil, errors.New("--on-conflict 只能是 overwrite / skip / rename")
	}
	if opts.Interval <= 0 {
		opts.Interval = 3
	}
	batch, err := collectLocalUploads(opts.Sources, opts.Dest, opts.Recursive, opts.Flat, opts.Include, opts.Exclude, opts.KeepJunk)
	if err != nil {
		return nil, err
	}
	if opts.Name != "" {
		if len(batch.Uploads) != 1 {
			return nil, fmt.Errorf("--name 只在恰好一个文件时可用，当前命中 %d 个", len(batch.Uploads))
		}
		batch.Uploads[0].Name = opts.Name
		batch.Uploads[0].Dest = joinPath(batch.Uploads[0].DestDir, opts.Name)
	}
	if len(batch.Uploads) == 0 {
		return summarizeUploadBatch(batch, !opts.Commit), nil
	}

	// Probe/create remote target directories via /api/cli
	dirSet := map[string]bool{}
	var uniqueDirs []string
	for _, u := range batch.Uploads {
		if !dirSet[u.DestDir] {
			dirSet[u.DestDir] = true
			uniqueDirs = append(uniqueDirs, u.DestDir)
		}
	}
	mode := "probe"
	if opts.Commit {
		if opts.NoCreate {
			mode = "require"
		} else {
			mode = "create"
		}
	}
	probeRaw, err := callWithTimeout(dir, host, Request{
		Command: "upload probe",
		Account: account,
		Params:  mustMarshal(uploadProbeParams{Dirs: uniqueDirs, Mode: mode}),
	}, 2*time.Minute)
	if err != nil {
		return nil, err
	}
	var probeResp struct {
		Dirs         map[string]uploadDirProbe `json:"dirs"`
		DirsToCreate []string                  `json:"dirs_to_create"`
	}
	if err := json.Unmarshal(probeRaw, &probeResp); err != nil {
		return nil, errors.New("无法解析目标目录探测结果")
	}
	batch.DirsToCreate = probeResp.DirsToCreate

	occupiedByDir := map[string]map[string]bool{}
	for d, info := range probeResp.Dirs {
		m := map[string]bool{}
		for _, fn := range info.Files {
			m[fn] = true
		}
		occupiedByDir[d] = m
	}

	for _, u := range batch.Uploads {
		info := probeResp.Dirs[u.DestDir]
		u.ParentID = info.DirID
		occ := occupiedByDir[u.DestDir]
		if occ == nil {
			occ = map[string]bool{}
			occupiedByDir[u.DestDir] = occ
		}
		u.Exists = occ[u.Name]
		if opts.OnConflict == "rename" {
			if u.Exists {
				u.RenamedFrom = u.Name
				u.Name = pickFreeUploadName(u.Name, occ)
				u.Dest = joinPath(u.DestDir, u.Name)
			}
			u.ConflictPolicy = "overwrite"
		} else {
			u.ConflictPolicy = opts.OnConflict
		}
		occ[u.Name] = true
	}

	if !opts.Commit {
		return summarizeUploadBatch(batch, true), nil
	}

	// Stream each file via POST /api/cli/upload
	for i, u := range batch.Uploads {
		if !quiet && !jsonMode {
			fmt.Fprintf(os.Stderr, "投递 %d/%d  %s  (%d B)\n", i+1, len(batch.Uploads), u.Name, u.Size)
		}
		task, uerr := streamUploadFile(dir, host, account, u)
		if uerr != nil {
			u.Status = upload.StatusFailed
			u.Error = uerr.Error()
			continue
		}
		u.TaskID = task.TaskID
		u.Status = task.Status
		u.Message = task.Message
	}

	if opts.NoWait {
		out := summarizeUploadBatch(batch, false)
		return out, nil
	}

	// Poll upload list & auto-resume failed tasks up to opts.Retry times
	var deadline time.Time
	if opts.Timeout > 0 {
		deadline = time.Now().Add(time.Duration(opts.Timeout * float64(time.Second)))
	}
	missingCounts := map[string]int{}
	for {
		pending := 0
		for _, u := range batch.Uploads {
			if u.TaskID != "" && !isUploadTerminal(u.Status) {
				pending++
			}
		}
		if pending == 0 {
			break
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			for _, u := range batch.Uploads {
				if u.TaskID != "" && !isUploadTerminal(u.Status) {
					u.Error = "等待上传超时，任务仍在服务端运行"
				}
			}
			break
		}
		time.Sleep(time.Duration(opts.Interval * float64(time.Second)))
		raw, err := callWithTimeout(dir, host, Request{
			Command: "upload list",
			Account: account,
			Params:  mustMarshal(uploadListParams{AllAccounts: false}),
		}, 30*time.Second)
		if err != nil {
			continue
		}
		var listResp struct {
			Tasks []upload.Task `json:"tasks"`
		}
		if json.Unmarshal(raw, &listResp) != nil {
			continue
		}
		byID := make(map[string]upload.Task, len(listResp.Tasks))
		for _, t := range listResp.Tasks {
			byID[t.TaskID] = t
		}
		for _, u := range batch.Uploads {
			if u.TaskID == "" || isUploadTerminal(u.Status) {
				continue
			}
			t, ok := byID[u.TaskID]
			if !ok {
				missingCounts[u.TaskID]++
				if missingCounts[u.TaskID] >= 10 {
					u.Status = upload.StatusFailed
					u.Error = "任务记录已从服务端消失"
				}
				continue
			}
			u.Status = t.Status
			u.Message = t.Message
			u.Error = t.Error
			if u.Status == upload.StatusFailed && u.Retries < opts.Retry {
				u.Retries++
				_, rerr := callWithTimeout(dir, host, Request{
					Command: "upload resume",
					Account: account,
					Params:  mustMarshal(uploadTaskIDsParams{TaskIDs: []string{u.TaskID}}),
				}, 30*time.Second)
				if rerr == nil {
					u.Status = upload.StatusPending
					u.Error = ""
				}
			}
		}
	}

	return summarizeUploadBatch(batch, false), nil
}

func summarizeUploadBatch(batch *localUploadBatch, dryRun bool) map[string]any {
	var totalBytes int64
	succeeded, failed := 0, 0
	for _, u := range batch.Uploads {
		totalBytes += u.Size
		if isUploadOK(u.Status) {
			succeeded++
		} else if u.Status != "" && isUploadTerminal(u.Status) {
			failed++
		}
	}
	return map[string]any{
		"dry_run":        dryRun,
		"total":          len(batch.Uploads),
		"bytes":          totalBytes,
		"succeeded":      succeeded,
		"failed":         failed,
		"dirs_to_create": batch.DirsToCreate,
		"uploads":        batch.Uploads,
		"skipped":        batch.Skipped,
	}
}

func streamUploadFile(dir, host string, account int64, u *localUploadItem) (*upload.Task, error) {
	f, err := os.Open(u.Local)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	base, client, err := buildHTTPClient(dir, host, 0)
	if err != nil {
		return nil, err
	}
	defer client.CloseIdleConnections()

	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		defer pw.Close()
		writeField := func(k, v string) error {
			return mw.WriteField(k, v)
		}
		if err := writeField("account_id", strconv.FormatInt(account, 10)); err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		_ = writeField("path", u.ParentID)
		_ = writeField("target_display_path", u.DestDir)
		_ = writeField("conflict_policy", u.ConflictPolicy)
		_ = writeField("display_name", u.Name)
		part, err := mw.CreateFormFile("file", u.Name)
		if err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		if _, err := io.Copy(part, f); err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		if err := mw.Close(); err != nil {
			_ = pw.CloseWithError(err)
		}
	}()

	req, err := http.NewRequest(http.MethodPost, base+"/api/cli/upload", pr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if err := attachRemoteCookie(req, host); err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("上传投递失败：%w", err)
	}
	defer resp.Body.Close()

	var result struct {
		Success bool         `json:"success"`
		Message string       `json:"message"`
		Data    *upload.Task `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, errors.New("上传响应解析失败")
	}
	if !result.Success || resp.StatusCode != 200 || result.Data == nil {
		if result.Message != "" {
			return nil, errors.New(result.Message)
		}
		return nil, errors.New("上传任务创建失败")
	}
	return result.Data, nil
}
