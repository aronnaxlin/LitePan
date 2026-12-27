package builtin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"litepan/internal/cache"
	"litepan/internal/core/driverexec"
	"litepan/internal/domain"
	"litepan/internal/driver"
	"litepan/internal/embyproxy"
	"litepan/internal/file"
	"litepan/internal/offlinedownload"
	"litepan/internal/settings"
	"litepan/internal/store"
	"litepan/internal/strm"
	"litepan/internal/strmscrape"
)

type memNode struct {
	id       string
	parentID string
	name     string
	isDir    bool
	size     int64
}

type fakeFileDriver struct {
	nextID int
	nodes  map[string]*memNode
}

func newFakeFileDriver() *fakeFileDriver {
	return &fakeFileDriver{
		nextID: 100,
		nodes: map[string]*memNode{
			"0": {id: "0", name: "/", isDir: true},
		},
	}
}

func (d *fakeFileDriver) Config() driver.Config      { return driver.Config{Name: "115_open"} }
func (d *fakeFileDriver) GetAddition() any           { return &struct{}{} }
func (d *fakeFileDriver) Init(context.Context) error { return nil }
func (d *fakeFileDriver) Drop(context.Context) error { return nil }
func (d *fakeFileDriver) Ping(context.Context) error { return nil }

func (d *fakeFileDriver) ListFiles(_ context.Context, parentID string) ([]domain.FileItem, error) {
	if parentID == "" || parentID == "/" {
		parentID = "0"
	}
	var out []domain.FileItem
	for _, n := range d.nodes {
		if n.id != "0" && n.parentID == parentID {
			out = append(out, domain.FileItem{ID: n.id, Name: n.name, Size: n.size, IsDir: n.isDir})
		}
	}
	return out, nil
}

func (d *fakeFileDriver) CreateFolder(_ context.Context, parentID, name string) (*domain.FileItem, error) {
	if parentID == "" || parentID == "/" {
		parentID = "0"
	}
	d.nextID++
	id := "id_" + strings.TrimSpace(time.Now().Format("150405")) + "_" + string(rune('a'+d.nextID%26)) + string(rune('0'+d.nextID%10))
	n := &memNode{id: id, parentID: parentID, name: name, isDir: true}
	d.nodes[id] = n
	return &domain.FileItem{ID: id, Name: name, IsDir: true}, nil
}

func (d *fakeFileDriver) RenameFile(_ context.Context, fileID, newName string) error {
	n, ok := d.nodes[fileID]
	if !ok {
		return domain.Errorf(domain.CodeNotFound, "not found")
	}
	n.name = newName
	return nil
}

func (d *fakeFileDriver) MoveFiles(_ context.Context, fileIDs []string, targetParentID, _ string) error {
	if targetParentID == "" || targetParentID == "/" {
		targetParentID = "0"
	}
	for _, id := range fileIDs {
		n, ok := d.nodes[id]
		if !ok {
			return domain.Errorf(domain.CodeNotFound, "not found")
		}
		// Simulate 115 changing file_id on move!
		d.nextID++
		newID := id + "_moved"
		delete(d.nodes, id)
		n.id = newID
		n.parentID = targetParentID
		d.nodes[newID] = n
	}
	return nil
}

func (d *fakeFileDriver) DeleteFiles(_ context.Context, fileIDs []string) error {
	for _, id := range fileIDs {
		delete(d.nodes, id)
	}
	return nil
}

type staticDriverProvider struct {
	drv driver.Driver
}

func (p staticDriverProvider) Get(context.Context, int64) (driver.Driver, error) {
	return p.drv, nil
}

func setupStage2Env(t *testing.T) (*Service, *fakeFileDriver, int64) {
	t.Helper()
	ctx := t.Context()
	db, err := store.Open(ctx, store.Options{Memory: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	repos := store.New(db)
	accID, err := repos.Accounts.Create(ctx, &domain.Account{
		Name:       "115-test",
		DriverType: "115_open",
		Config:     `{"root_folder_id":"0"}`,
		IsActive:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	drv := newFakeFileDriver()
	exec := driverexec.New(staticDriverProvider{drv: drv}, nil)
	memCache := cache.NewService(cache.Options{})
	t.Cleanup(memCache.Close)
	hits := cache.NewHitTracker()
	setSvc, err := settings.New(ctx, repos.Configs)
	if err != nil {
		t.Fatal(err)
	}
	fileSvc := file.NewService(exec, memCache, repos.Accounts, nil, setSvc, hits)

	svc := &Service{
		Store:          repos,
		CLIState:       store.NewCLIState(db),
		Files:          fileSvc,
		Cache:          memCache,
		ListHits:       hits,
		Settings:       setSvc,
		verifyAttempts: 3,
		verifyDelay:    time.Millisecond,
	}
	return svc, drv, accID
}

func TestStage2FileExecutorAndUndo(t *testing.T) {
	ctx := t.Context()
	svc, drv, accID := setupStage2Env(t)

	// Seed /Incoming/Show - 01 [1080p].mkv
	drv.nodes["dir_in"] = &memNode{id: "dir_in", parentID: "0", name: "Incoming", isDir: true}
	drv.nodes["file_ep1"] = &memNode{id: "file_ep1", parentID: "dir_in", name: "[Sub] Frieren - 01 [1080p HEVC].mkv", isDir: false, size: 12345}

	// ls --parse
	res, err := svc.Execute(ctx, Request{Command: "ls", Account: accID, Params: mustMarshal(lsParams{Path: "/Incoming", Parse: true})})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(res)
	if !strings.Contains(string(raw), `"episode":1`) || !strings.Contains(string(raw), `"episode_source":"dash"`) {
		t.Fatalf("ls --parse missing episode parse: %s", raw)
	}

	// tree & find
	if _, err := svc.Execute(ctx, Request{Command: "tree", Account: accID, Params: mustMarshal(treeParams{Path: "/", Depth: 3})}); err != nil {
		t.Fatal(err)
	}
	findRes, err := svc.Execute(ctx, Request{Command: "find", Account: accID, Params: mustMarshal(findParams{Keyword: "frieren", Under: "/", Depth: 3})})
	if err != nil {
		t.Fatal(err)
	}
	if m := findRes.(map[string]any); m["count"].(int) != 1 {
		t.Fatalf("find count=%v", m["count"])
	}

	// mv dry-run must NOT mutate drive
	mvReq := Request{
		Command: "mv",
		Account: accID,
		Commit:  false,
		Params:  mustMarshal(mvParams{Source: "/Incoming/[Sub] Frieren - 01 [1080p HEVC].mkv", Dest: "/Animate/Frieren (2023) {tmdb-209867}/Season 01", RenameTo: "Frieren (2023) S01E01.mkv"}),
	}
	dryRes, err := svc.Execute(ctx, mvReq)
	if err != nil {
		t.Fatal(err)
	}
	if !dryRes.(map[string]any)["dry_run"].(bool) {
		t.Fatal("expected dry_run=true")
	}
	if _, ok := drv.nodes["file_ep1"]; !ok {
		t.Fatal("dry-run mutated drive")
	}

	// mv --commit: creates dest dir, renames, moves, captures new 115 file_id, saves journal
	mvReq.Commit = true
	commitRes, err := svc.Execute(ctx, mvReq)
	if err != nil {
		t.Fatal(err)
	}
	cm := commitRes.(map[string]any)
	if !cm["ok"].(bool) {
		t.Fatalf("mv commit failed: %+v", cm)
	}
	journalID, _ := cm["journal_id"].(string)
	if journalID == "" {
		t.Fatal("missing journal_id")
	}
	// Verify file exists at destination with new ID after simulated 115 ID change
	if _, ok := drv.nodes["file_ep1_moved"]; !ok {
		t.Fatal("expected moved node with new id")
	}

	// organize history lists the journal
	histRes, err := svc.Execute(ctx, Request{Command: "organize history", Account: accID})
	if err != nil {
		t.Fatal(err)
	}
	if histRes.(map[string]any)["count"].(int) != 1 {
		t.Fatalf("expected 1 journal, got %+v", histRes)
	}

	// organize undo --commit moves the file back to /Incoming with original name!
	undoRes, err := svc.Execute(ctx, Request{Command: "organize undo", Account: accID, Commit: true, Params: mustMarshal(undoParams{JournalID: journalID})})
	if err != nil {
		t.Fatal(err)
	}
	if !undoRes.(map[string]any)["ok"].(bool) {
		t.Fatalf("undo failed: %+v", undoRes)
	}
	back, err := svc.tryResolve(ctx, &domain.Account{ID: accID, DriverType: "115_open", Config: `{"root_folder_id":"0"}`}, "/Incoming/[Sub] Frieren - 01 [1080p HEVC].mkv", true)
	if err != nil || back == nil {
		t.Fatalf("expected file restored to /Incoming, got %v %v", back, err)
	}
}

func TestStage2CacheAndEmbyAndBindings(t *testing.T) {
	ctx := t.Context()
	svc, _, accID := setupStage2Env(t)

	// Cache stats + clear
	svc.Cache.Set("k1", "v1", time.Minute)
	if _, err := svc.Execute(ctx, Request{Command: "cache stats", Account: accID}); err != nil {
		t.Fatal(err)
	}
	clr, err := svc.Execute(ctx, Request{Command: "cache clear", Account: accID})
	if err != nil || clr.(map[string]any)["cleared_count"].(int) != 1 {
		t.Fatalf("cache clear: %+v %v", clr, err)
	}

	// Emby refresh request builder enforces mode=library on v1.0.0
	req, err := buildEmbyRefreshRequest("lib-animate", "", "cfg-1")
	if err != nil || req.Mode != "library" || req.LibraryID != "lib-animate" || req.ConfigID != "cfg-1" {
		t.Fatalf("bad emby refresh req: %+v %v", req, err)
	}
	if _, err := buildEmbyRefreshRequest("lib-animate", "global", ""); err == nil {
		t.Fatal("accepted conflicting library + global mode")
	}

	// Path -> Emby library bindings stored in cli_kv
	if _, err := svc.Execute(ctx, Request{Command: "task bindings", Account: accID, Params: mustMarshal(bindingParams{Action: "set", Path: "/Animate", LibraryID: "lib-ani"})}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Execute(ctx, Request{Command: "task bindings", Account: accID, Params: mustMarshal(bindingParams{Action: "set", Path: "/Animate/Hentai", LibraryID: "lib-h"})}); err != nil {
		t.Fatal(err)
	}
	bindings, err := svc.listEmbyBindings(ctx)
	if err != nil || len(bindings) != 2 {
		t.Fatalf("bindings: %+v %v", bindings, err)
	}
	if b := matchEmbyBinding(bindings, "/Animate/Hentai/Show (2025)"); b == nil || b.LibraryID != "lib-h" {
		t.Fatalf("expected deepest binding lib-h, got %+v", b)
	}
	if b := matchEmbyBinding(bindings, "/Animate/Frieren (2023)"); b == nil || b.LibraryID != "lib-ani" {
		t.Fatalf("expected lib-ani, got %+v", b)
	}

	// Emby config & test nil-safety
	svc.EmbyProxy = embyproxy.New(embyproxy.Options{Settings: svc.Settings})
	if _, err := svc.Execute(ctx, Request{Command: "emby config", Account: accID}); err != nil {
		t.Fatal(err)
	}
}

func TestStage2StrmAndPublish(t *testing.T) {
	ctx := t.Context()
	svc, drv, accID := setupStage2Env(t)

	strmRoot := t.TempDir()
	svc.Strm = strm.NewService(strm.ServiceOptions{
		Repo:     svc.Store.StrmTasks,
		Runs:     svc.Store.StrmRuns,
		Branches: svc.Store.StrmBranches,
		DirCache: svc.Store.StrmDirCache,
		Files:    svc.Files,
		Settings: svc.Settings,
		StrmDir:  strmRoot,
		Secret:   []byte("test-secret"),
	})

	// Create remote /Animate/Show (2026) {tmdb-12345}/Season 01/Show S01E01.mkv
	drv.nodes["d_ani"] = &memNode{id: "d_ani", parentID: "0", name: "Animate", isDir: true}
	drv.nodes["d_show"] = &memNode{id: "d_show", parentID: "d_ani", name: "Show (2026) {tmdb-12345}", isDir: true}
	drv.nodes["d_s1"] = &memNode{id: "d_s1", parentID: "d_show", name: "Season 01", isDir: true}
	drv.nodes["f_e1"] = &memNode{id: "f_e1", parentID: "d_s1", name: "Show S01E01.mkv", isDir: false, size: 10 << 20}

	if _, err := svc.Strm.CreateTask(ctx, &domain.StrmTask{
		Name:         "Animate",
		AccountID:    accID,
		ParentID:     "d_ani",
		Path:         "/Animate",
		Recursive:    true,
		ScanMode:     domain.StrmScanModeIncrementalUpdate,
		OutputFolder: "Animate",
	}); err != nil {
		t.Fatal(err)
	}

	// strm dir-status & generate-here
	ds, err := svc.Execute(ctx, Request{Command: "strm dir-status", Account: accID, Params: mustMarshal(strmDirParams{Path: "/Animate/Show (2026) {tmdb-12345}/Season 01"})})
	if err != nil || ds.(map[string]any)["pending_strm"].(int64) != 1 {
		t.Fatalf("dir-status: %+v %v", ds, err)
	}

	// task publish (skip emby, no scrape configured) generates .strm via GenerateCurrentDirectory
	pubRes, err := svc.Execute(ctx, Request{
		Command: "task publish",
		Account: accID,
		Params: mustMarshal(publishParams{
			Paths:    []string{"/Animate/Show (2026) {tmdb-12345}"},
			SkipEmby: true,
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	pm := pubRes.(map[string]any)
	if pm["failed"].(int) != 0 {
		t.Fatalf("publish failed: %+v", pm)
	}
	expectedStrm := filepath.Join(strmRoot, "Animate", "Show (2026) {tmdb-12345}", "Season 01", "Show S01E01.strm")
	if _, err := os.Stat(expectedStrm); err != nil {
		t.Fatalf("expected strm at %s: %v", expectedStrm, err)
	}

	// Check persisted publish job
	jobID := pm["job_id"].(string)
	if _, err := svc.Execute(ctx, Request{Command: "task job", Account: accID, Params: mustMarshal(jobQueryParams{JobID: jobID})}); err != nil {
		t.Fatal(err)
	}

	// pickScrapeWorks matches work for both exact work path and season sub-path
	works := []strmscrape.Item{
		{ID: "w1", RelDir: "Show (2026) {tmdb-12345}"},
		{ID: "w2", RelDir: "Other (2025) {tmdb-99999}"},
	}
	picked := pickScrapeWorks(works, "Show (2026) {tmdb-12345}/Season 01/Show S01E01.mkv")
	if len(picked) != 1 || picked[0].ID != "w1" {
		t.Fatalf("pickScrapeWorks: %+v", picked)
	}
}

func TestStage2OfflineInfoHashAndUploadCollect(t *testing.T) {
	// 40-char hex magnet
	hexHash := "0123456789abcdef0123456789abcdef01234567"
	if got := extractInfoHash("magnet:?xt=urn:btih:" + strings.ToUpper(hexHash) + "&dn=test"); got != hexHash {
		t.Fatalf("hex info_hash: got %q", got)
	}
	// 32-char base32 magnet (all 'A' = 20 zero bytes)
	if got := extractInfoHash("magnet:?xt=urn:btih:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"); got != strings.Repeat("0", 40) {
		t.Fatalf("base32 info_hash: got %q", got)
	}

	tasks := []offlinedownload.Task{
		{TaskID: "t1", InfoHash: hexHash, CreatedAt: 100},
		{TaskID: "t2", InfoHash: hexHash, CreatedAt: 200},
	}
	matched, unmatched := matchSubmittedOfflineTasks([]string{"magnet:?xt=urn:btih:" + hexHash}, tasks, 150)
	if len(unmatched) != 0 || len(matched) != 1 || matched[0].TaskID != "t2" {
		t.Fatalf("matchSubmittedOfflineTasks: %+v %+v", matched, unmatched)
	}

	// Local upload collection: filters junk, respects globs, rename free name
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "ep01.mkv"), []byte("video"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, ".DS_Store"), []byte("junk"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "readme.txt"), []byte("txt"), 0o600)

	batch, err := collectLocalUploads([]string{dir}, "/Incoming", true, false, []string{"*.mkv"}, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Uploads) != 1 || batch.Uploads[0].Name != "ep01.mkv" || len(batch.Skipped) != 2 {
		t.Fatalf("collectLocalUploads: uploads=%+v skipped=%+v", batch.Uploads, batch.Skipped)
	}
	occ := map[string]bool{"ep01.mkv": true, "ep01 (1).mkv": true}
	if got := pickFreeUploadName("ep01.mkv", occ); got != "ep01 (2).mkv" {
		t.Fatalf("pickFreeUploadName: got %q", got)
	}
}

func TestStage2ParseCLI(t *testing.T) {
	t.Setenv("LITEPAN_ACCOUNT_ID", "1")
	valid := [][]string{
		{"ls", "/Animate", "--dirs", "--parse", "--json"},
		{"tree", "/Movie", "-d", "3"},
		{"find", "frieren", "--under", "/Animate"},
		{"mkdir", "/Animate/New", "--commit"},
		{"mv", "/Incoming/a.mkv", "/Animate/Show", "--as", "b.mkv", "--no-create"},
		{"rename", "/Incoming/a.mkv", "b.mkv", "--commit"},
		{"rm", "/Incoming/a.mkv", "/Incoming/b.mkv"},
		{"organize", "history", "--limit", "5"},
		{"organize", "undo", "j1", "--commit"},
		{"cache", "refresh", "2"},
		{"strm", "run", "1", "--mode", "full", "--wait", "--timeout", "300"},
		{"strm", "scrape", "items", "--task", "1", "-k", "tmdb-123", "--limit", "20"},
		{"strm", "scrape", "rematch", "item1", "--tmdb", "209867", "--task", "1", "--type", "tv", "--year", "2023"},
		{"emby", "refresh", "-l", "lib-1", "--config-id", "cfg-1"},
		{"task", "bindings", "set", "/Animate", "lib-1"},
		{"task", "publish", "/Animate/Show", "--detach", "--json"},
		{"task", "pipeline", "--strm-task", "1", "--cache-config", "1", "--skip-emby"},
		{"offline", "add", "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567", "--dest", "/云下载", "--wait"},
		{"offline", "wait", "task-1", "task-2"},
		{"upload", "add", "/tmp/a.mkv", "--dest", "/云下载", "-r", "--on-conflict", "rename", "--include", "*.mkv"},
		{"upload", "concurrency", "4"},
	}
	for _, argv := range valid {
		if _, err := parseCLI(argv); err != nil {
			t.Errorf("parseCLI(%v) failed: %v", argv, err)
		}
	}
	invalid := [][]string{
		{"strm", "scrape", "run", "--task", "0"},
		{"cache", "refresh", "abc"},
		{"upload", "add", "/tmp/a.mkv"},
		{"task", "publish"},
		{"offline", "wait"},
		{"emby", "refresh", "--commit"},
	}
	for _, argv := range invalid {
		if _, err := parseCLI(argv); err == nil {
			t.Errorf("parseCLI(%v) unexpectedly succeeded", argv)
		}
	}
}
