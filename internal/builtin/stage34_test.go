package builtin

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode"

	"litepan/internal/domain"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jsonResp(status int, body any) *http.Response {
	b, _ := json.Marshal(body)
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(b)),
	}
}

func TestNamingHelpers(t *testing.T) {
	sd := parseShowDir("葬送的芙莉莲 (2023) {tmdb-209867}")
	if !sd.Tagged || sd.TMDBID == nil || *sd.TMDBID != 209867 || sd.Year == nil || *sd.Year != 2023 || sd.Title != "葬送的芙莉莲" {
		t.Fatalf("unexpected parseShowDir: %+v", sd)
	}
	sd2 := parseShowDir("Harry Potter (2026) {tmdb=224377}")
	if !sd2.Tagged || sd2.TMDBID == nil || *sd2.TMDBID != 224377 {
		t.Fatalf("unexpected parseShowDir '=' form: %+v", sd2)
	}
	if s := parseSeasonDir("Season 02"); s == nil || *s != 2 {
		t.Fatalf("parseSeasonDir failed: %v", s)
	}
	if s := parseSeasonDir("Specials"); s == nil || *s != 0 {
		t.Fatalf("parseSeasonDir Specials failed: %v", s)
	}
	if h := parseSeasonHint("进击的巨人 第三季 05.mkv"); h == nil || *h != 3 {
		t.Fatalf("parseSeasonHint CN failed: %v", h)
	}
	stem, ext := splitMediaExt("Show (2023) S01E01.JPSC.ass")
	if stem != "Show (2023) S01E01" || ext != ".JPSC.ass" {
		t.Fatalf("splitMediaExt got %q %q", stem, ext)
	}
	g := guessEpisode("Show (2023) S01E25 - Shroud.mkv")
	if g.Kind != "video" || g.Season == nil || *g.Season != 1 || g.Episode == nil || *g.Episode != 25 || g.Version != "Shroud" {
		t.Fatalf("guessEpisode version failed: %+v", g)
	}
	groups, orphans := companionGroups([]EpisodeGuess{
		guessEpisode("Show S01E01.mkv"),
		guessEpisode("Show S01E01.sc.ass"),
		guessEpisode("Unmatched.srt"),
	})
	if len(groups) != 1 || len(groups[0].companions) != 1 || len(orphans) != 1 {
		t.Fatalf("companionGroups got groups=%d orphans=%d", len(groups), len(orphans))
	}
	y := 2023
	tid := 209867
	if got := formatShowDir("Frieren: Beyond", &y, &tid); got != "Frieren Beyond (2023) {tmdb-209867}" {
		t.Fatalf("formatShowDir got %q", got)
	}
	if got := formatEpisode("Frieren", 1, 5, ".mkv", &y, "BD"); got != "Frieren (2023) S01E05 - BD.mkv" {
		t.Fatalf("formatEpisode got %q", got)
	}
}

func TestTMDBClientAndHandlers(t *testing.T) {
	svc, _, accID := setupStage2Env(t)
	ctx := t.Context()

	var seenAuth, seenAPIKey string
	svc.tmdbTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		seenAuth = r.Header.Get("Authorization")
		seenAPIKey = r.URL.Query().Get("api_key")
		switch {
		case r.URL.Path == "/3/search/multi":
			return jsonResp(200, map[string]any{
				"results": []any{
					map[string]any{
						"id":             209867,
						"media_type":     "tv",
						"name":           "葬送的芙莉莲",
						"original_name":  "葬送のフリーレン",
						"first_air_date": "2023-09-29",
						"popularity":     123.4,
					},
				},
			}), nil
		case r.URL.Path == "/3/tv/209867":
			name := "葬送的芙莉莲"
			if r.URL.Query().Get("language") == "en-US" {
				name = "Frieren: Beyond Journey's End"
			}
			return jsonResp(200, map[string]any{
				"id":                 209867,
				"name":               name,
				"original_name":      "葬送のフリーレン",
				"first_air_date":     "2023-09-29",
				"number_of_seasons":  1,
				"number_of_episodes": 28,
				"seasons": []any{
					map[string]any{"season_number": 1, "name": "第 1 季", "episode_count": 28, "air_date": "2023-09-29"},
				},
			}), nil
		case r.URL.Path == "/3/tv/209867/translations":
			return jsonResp(200, map[string]any{
				"translations": []any{
					map[string]any{"iso_639_1": "zh", "iso_3166_1": "CN", "data": map[string]any{"name": "葬送的芙莉莲"}},
					map[string]any{"iso_639_1": "en", "iso_3166_1": "US", "data": map[string]any{"name": "Frieren: Beyond Journey's End"}},
				},
			}), nil
		case r.URL.Path == "/3/tv/209867/season/1":
			return jsonResp(200, map[string]any{
				"name": "第 1 季",
				"episodes": []any{
					map[string]any{"episode_number": 1, "name": "冒险的终点", "air_date": "2023-09-29"},
				},
			}), nil
		default:
			return jsonResp(404, map[string]any{"status_message": "not found"}), nil
		}
	})

	// Test v3 API key via tmdb login
	if _, err := svc.Execute(ctx, Request{Command: "tmdb login", Account: accID, Text: "v3shortkey123456"}); err != nil {
		t.Fatalf("tmdb login v3 failed: %v", err)
	}
	if seenAPIKey != "v3shortkey123456" || seenAuth != "" {
		t.Fatalf("expected v3 api_key auth, got key=%q auth=%q", seenAPIKey, seenAuth)
	}

	// Test v3 API key error redaction on network/proxy failure
	origTr := svc.tmdbTransport
	svc.tmdbTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, &url.Error{Op: "Get", URL: r.URL.String(), Err: errors.New("proxy connect refused")}
	})
	if _, err := svc.Execute(ctx, Request{Command: "tmdb login", Account: accID, Text: "v3secretkey999"}); err == nil || strings.Contains(err.Error(), "v3secretkey999") {
		t.Fatalf("expected redacted TMDB error without raw api_key, got: %v", err)
	}
	svc.tmdbTransport = origTr

	// Test v4 Bearer JWT token
	jwtToken := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.signature"
	if _, err := svc.Execute(ctx, Request{Command: "tmdb login", Account: accID, Text: jwtToken}); err != nil {
		t.Fatalf("tmdb login v4 failed: %v", err)
	}
	if seenAuth != "Bearer "+jwtToken {
		t.Fatalf("expected Bearer auth, got %q", seenAuth)
	}

	// Search with translations
	res, err := svc.Execute(ctx, Request{
		Command: "tmdb search",
		Account: accID,
		Params:  mustMarshal(tmdbSearchParams{Query: "Frieren", Translations: true}),
	})
	if err != nil {
		t.Fatalf("tmdb search failed: %v", err)
	}
	m := res.(map[string]any)
	cands := m["results"].([]tmdbCandidate)
	if len(cands) != 1 || cands[0].Translations["en-US"] != "Frieren: Beyond Journey's End" {
		t.Fatalf("unexpected tmdb search result: %+v", cands)
	}

	// Name generation
	nameRes, err := svc.Execute(ctx, Request{
		Command: "tmdb name",
		Account: accID,
		Params:  mustMarshal(tmdbNameParams{TMDBID: 209867, MediaType: "tv", Language: "zh-CN", Season: intPtr(1)}),
	})
	if err != nil {
		t.Fatalf("tmdb name failed: %v", err)
	}
	nm := nameRes.(map[string]any)
	if nm["show_dir"] != "葬送的芙莉莲 (2023) {tmdb-209867}" || nm["season_dir"] != "Season 01" {
		t.Fatalf("unexpected tmdb name: %+v", nm)
	}
}

func intPtr(v int) *int { return &v }

func TestMediaScanDoctorIntakeExplain(t *testing.T) {
	svc, drv, accID := setupStage2Env(t)
	ctx := t.Context()

	// Build cloud tree:
	// /Animate/CollisionTV (2012) {tmdb-71376}/Season 01/Show S01E01.mkv + duplicate + multi-version
	// /Animate/CollisionMovie (1995) {tmdb-71376}/Movie.mkv
	// /Animate/Frieren (2023) {tmdb-209867}/Season 01/Frieren S01E01.mkv
	// /Animate/葬送的芙莉莲 (2023) {tmdb-209867}/Season 01/Frieren S01E02.mkv
	// /Animate/UntaggedShow/
	// /Incoming/[Nekomoe] Frieren - 01 [1080p].mkv/Frieren 01.mkv + Frieren 01.sc.ass
	// /Incoming/ubuntu-24.04-amd64.iso
	drv.nodes["lib_a"] = &memNode{id: "lib_a", parentID: "0", name: "Animate", isDir: true}
	drv.nodes["col_tv"] = &memNode{id: "col_tv", parentID: "lib_a", name: "CollisionTV (2012) {tmdb-71376}", isDir: true}
	drv.nodes["col_tv_s1"] = &memNode{id: "col_tv_s1", parentID: "col_tv", name: "Season 01", isDir: true}
	drv.nodes["dup1"] = &memNode{id: "dup1", parentID: "col_tv_s1", name: "CollisionTV S01E01.mkv", size: 100}
	drv.nodes["dup2"] = &memNode{id: "dup2", parentID: "col_tv_s1", name: "CollisionTV S01E01.mp4", size: 100}
	drv.nodes["mv1"] = &memNode{id: "mv1", parentID: "col_tv_s1", name: "CollisionTV S01E02.mkv", size: 100}
	drv.nodes["mv2"] = &memNode{id: "mv2", parentID: "col_tv_s1", name: "CollisionTV S01E02 - BD.mkv", size: 100}
	drv.nodes["col_mv"] = &memNode{id: "col_mv", parentID: "lib_a", name: "CollisionMovie (1995) {tmdb-71376}", isDir: true}
	drv.nodes["col_mv_f"] = &memNode{id: "col_mv_f", parentID: "col_mv", name: "CollisionMovie (1995).mkv", size: 100}
	drv.nodes["sp1"] = &memNode{id: "sp1", parentID: "lib_a", name: "Frieren (2023) {tmdb-209867}", isDir: true}
	drv.nodes["sp1_s1"] = &memNode{id: "sp1_s1", parentID: "sp1", name: "Season 01", isDir: true}
	drv.nodes["sp1_f"] = &memNode{id: "sp1_f", parentID: "sp1_s1", name: "Frieren (2023) S01E01.mkv", size: 100}
	drv.nodes["sp2"] = &memNode{id: "sp2", parentID: "lib_a", name: "葬送的芙莉莲 (2023) {tmdb-209867}", isDir: true}
	drv.nodes["sp2_s1"] = &memNode{id: "sp2_s1", parentID: "sp2", name: "Season 01", isDir: true}
	drv.nodes["sp2_f"] = &memNode{id: "sp2_f", parentID: "sp2_s1", name: "葬送的芙莉莲 (2023) S01E02.mkv", size: 100}
	drv.nodes["untag"] = &memNode{id: "untag", parentID: "lib_a", name: "UntaggedShow", isDir: true}

	drv.nodes["inc"] = &memNode{id: "inc", parentID: "0", name: "Incoming", isDir: true}
	drv.nodes["wrap"] = &memNode{id: "wrap", parentID: "inc", name: "[Nekomoe] Frieren - 01 [1080p].mkv", isDir: true}
	drv.nodes["wrap_v"] = &memNode{id: "wrap_v", parentID: "wrap", name: "Frieren 01.mkv", size: 500}
	drv.nodes["wrap_s"] = &memNode{id: "wrap_s", parentID: "wrap", name: "Frieren 01.sc.ass", size: 50}
	drv.nodes["iso"] = &memNode{id: "iso", parentID: "inc", name: "ubuntu-24.04-amd64.iso", size: 1000}

	// Mock TMDB for doctor --verify-tmdb
	t.Setenv("LITEPAN_TMDB_TOKEN", "testv3key")
	svc.tmdbTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/3/movie/71376":
			return jsonResp(200, map[string]any{"id": 71376, "title": "CollisionMovie", "original_title": "CollisionMovie", "release_date": "1995-01-01"}), nil
		case "/3/tv/71376":
			return jsonResp(200, map[string]any{"id": 71376, "name": "CollisionTV", "original_name": "CollisionTV", "first_air_date": "2012-01-01"}), nil
		case "/3/tv/209867":
			return jsonResp(200, map[string]any{"id": 209867, "name": "葬送的芙莉莲", "original_name": "Frieren", "first_air_date": "2023-09-29"}), nil
		case "/3/tv/209867/translations":
			return jsonResp(200, map[string]any{
				"translations": []any{
					map[string]any{"iso_639_1": "zh", "iso_3166_1": "CN", "data": map[string]any{"name": "葬送的芙莉莲"}},
					map[string]any{"iso_639_1": "en", "iso_3166_1": "US", "data": map[string]any{"name": "Frieren"}},
				},
			}), nil
		default:
			return jsonResp(404, map[string]any{}), nil
		}
	})

	// Scan
	scanOut, err := svc.Execute(ctx, Request{Command: "scan", Account: accID, Params: mustMarshal(scanParams{Library: "/Animate"})})
	if err != nil {
		t.Fatalf("scan failed: %v", err)
	}
	if scanOut.(map[string]any)["show_count"].(int) != 5 {
		t.Fatalf("expected 5 shows, got %+v", scanOut)
	}

	// Doctor with --verify-tmdb & severity=info
	docOut, err := svc.Execute(ctx, Request{
		Command: "doctor",
		Account: accID,
		Params:  mustMarshal(doctorParams{Libraries: []string{"/Animate"}, Severity: "info", VerifyTMDB: true}),
	})
	if err != nil {
		t.Fatalf("doctor failed: %v", err)
	}
	kinds := map[string]bool{}
	for _, iss := range docOut.(map[string]any)["issues"].([]DoctorIssue) {
		kinds[iss.Kind] = true
	}
	for _, want := range []string{"tmdb_type_collision", "split_show", "ambiguous_duplicate", "multi_version", "missing_tmdb_tag", "empty_show"} {
		if !kinds[want] {
			t.Errorf("doctor missing expected issue kind %q; got %+v", want, kinds)
		}
	}

	// Intake (wrapper dir penetration + skipping ISO)
	intakeOut, err := svc.Execute(ctx, Request{
		Command: "intake",
		Account: accID,
		Params:  mustMarshal(intakeParams{Staging: "/Incoming", ShowSkipped: true}),
	})
	if err != nil {
		t.Fatalf("intake failed: %v", err)
	}
	im := intakeOut.(map[string]any)
	if im["needs_tmdb"].(int) != 1 || im["unlikely_tmdb"].(int) != 1 {
		t.Fatalf("unexpected intake counts: %+v", im)
	}
	groups := im["groups"].([]map[string]any)
	items := groups[0]["items"].([]map[string]any)
	if items[0]["source_path"] != "/Incoming/[Nekomoe] Frieren - 01 [1080p].mkv/Frieren 01.mkv" {
		t.Fatalf("wrapper penetration failed: %+v", items[0])
	}

	// Explain
	expShort := explainName("[SubGroup] Frieren - 01 [1080p][HEVC].mkv", "")
	if len(expShort["query_candidates"].([]string)) == 0 || expShort["query_candidates"].([]string)[0] != "Frieren" || len(expShort["raw_fallbacks"].([]string)) == 0 {
		t.Fatalf("unexpected explain short output: %+v", expShort)
	}
	expOK := explainName("Frieren Beyond Journeys End - 01.mkv", "")
	if expOK["confidence"] != "ok" {
		t.Fatalf("expected confidence ok for clean filename, got %+v", expOK)
	}
}

func TestOrganizePlanValidateApply(t *testing.T) {
	svc, drv, accID := setupStage2Env(t)
	ctx := t.Context()

	drv.nodes["inc"] = &memNode{id: "inc", parentID: "0", name: "Incoming", isDir: true}
	drv.nodes["f1"] = &memNode{id: "f1", parentID: "inc", name: "Frieren - 01.mkv", size: 100}
	drv.nodes["lib"] = &memNode{id: "lib", parentID: "0", name: "Animate", isDir: true}

	// Skeleton plan
	planOut, err := svc.Execute(ctx, Request{Command: "organize plan", Account: accID, Params: mustMarshal(organizePlanParams{Source: "/Incoming"})})
	if err != nil {
		t.Fatalf("organize plan failed: %v", err)
	}
	doc := planOut.(PlanDocument)
	if len(doc.Actions) != 1 {
		t.Fatalf("expected 1 skeleton action, got %d", len(doc.Actions))
	}
	// Skeleton plans with blank rename/relocate targets must validate cleanly and list unfilled actions.
	skelDoc := &PlanDocument{
		Version: 1,
		Actions: []Action{
			{ID: "r1", Op: "rename", SrcPath: "/Animate/UntaggedShow", To: ""},
			{ID: "m1", Op: "relocate", SrcPath: "/Incoming/Frieren - 01.mkv"},
		},
	}
	_, _, skelUnfilled, err := validatePlanDocument(skelDoc)
	if err != nil || len(skelUnfilled) != 2 {
		t.Fatalf("skeleton plan should validate with 2 unfilled actions, got err=%v unfilled=%v", err, skelUnfilled)
	}
	if _, err := svc.Execute(ctx, Request{Command: "organize apply", Account: accID, Commit: true, Params: mustMarshal(organizeApplyParams{Plan: *skelDoc})}); err == nil {
		t.Fatal("expected commit with unfilled skeleton actions to fail")
	}

	// Cycle detection in validatePlanDocument
	badDoc := &PlanDocument{
		Version: 1,
		Actions: []Action{
			{ID: "a1", Op: "mkdir", Path: "/A", DependsOn: []string{"a2"}},
			{ID: "a2", Op: "mkdir", Path: "/B", DependsOn: []string{"a1"}},
		},
	}
	if _, _, _, err := validatePlanDocument(badDoc); err == nil {
		t.Fatal("expected cycle error")
	}

	// File-based validation
	planPath := filepath.Join(t.TempDir(), "plan.json")
	goodDoc := PlanDocument{
		Version: 1,
		Actions: []Action{
			{ID: "mk", Op: "mkdir", Path: "/Animate/Frieren (2023) {tmdb-209867}/Season 01"},
			{ID: "mv1", Op: "relocate", SrcPath: "/Incoming/Frieren - 01.mkv", DstDir: "/Animate/Frieren (2023) {tmdb-209867}/Season 01", To: "Frieren (2023) S01E01.mkv", DependsOn: []string{"mk"}},
		},
	}
	rawPlan, _ := json.Marshal(goodDoc)
	_ = os.WriteFile(planPath, rawPlan, 0o644)
	valOut, err := validatePlanFileClient(planPath, os.ReadFile)
	if err != nil || valOut["valid"] != true {
		t.Fatalf("validatePlanFileClient failed: %v %+v", err, valOut)
	}

	// Dry-run apply
	dryOut, err := svc.Execute(ctx, Request{
		Command: "organize apply",
		Account: accID,
		Commit:  false,
		Params:  mustMarshal(organizeApplyParams{Plan: goodDoc}),
	})
	if err != nil || dryOut.(map[string]any)["dry_run"] != true {
		t.Fatalf("organize apply dry-run failed: %v %+v", err, dryOut)
	}

	// Commit apply + verify journal & undo
	comOut, err := svc.Execute(ctx, Request{
		Command: "organize apply",
		Account: accID,
		Commit:  true,
		Params:  mustMarshal(organizeApplyParams{Plan: goodDoc}),
	})
	if err != nil {
		t.Fatalf("organize apply commit failed: %v", err)
	}
	cm := comOut.(map[string]any)
	if cm["ok"] != true || cm["journal_id"] == "" {
		t.Fatalf("unexpected commit result: %+v", cm)
	}
	if _, err := svc.resolvePath(ctx, &domain.Account{ID: accID, DriverType: "115_open", Config: `{"root_folder_id":"0"}`}, "/Animate/Frieren (2023) {tmdb-209867}/Season 01/Frieren (2023) S01E01.mkv", true); err != nil {
		t.Fatalf("relocated file not found: %v", err)
	}
}

func TestSourcesAndExternalPlugins(t *testing.T) {
	// Title facts & dedup
	if sz := parseHumanSize("1.5 GiB"); sz == nil || *sz < 1024*1024*1024 {
		t.Fatalf("parseHumanSize failed: %v", sz)
	}
	if !isSeasonPackTitle("[SweetSub] Frieren 01-28 [1080p]") {
		t.Fatal("expected season pack true")
	}
	if g := releaseGroupTitle("[LoliHouse] Frieren - 01.mkv"); g != "LoliHouse" {
		t.Fatalf("releaseGroupTitle got %q", g)
	}
	if sub := subtitleKind("[LoliHouse] Frieren [简繁内封字幕][1080p]", nil); sub != "简繁" {
		t.Fatalf("subtitleKind got %q", sub)
	}
	if res := releaseResolution("Show 2160p WEB-DL HEVC", nil); res != "2160p" {
		t.Fatalf("releaseResolution got %q", res)
	}
	if src := releaseSource("Show 2160p WEB-DL HEVC", nil); src != "WEB" {
		t.Fatalf("releaseSource got %q", src)
	}
	if cod := releaseVideoCodec("Show 2160p WEB-DL HEVC", nil); cod != "h265" {
		t.Fatalf("releaseVideoCodec got %q", cod)
	}

	s10, s50 := 10, 50
	merged := mergeReleases([][]Release{
		{{Provider: "anime_fetcher", SubSource: "nyaa", InfoHash: "aaa", Title: "Show [EngSub]", Subtitles: "无中文字幕", Seeders: &s50}},
		{{Provider: "anime_fetcher", SubSource: "anime_garden", InfoHash: "aaa", Title: "Show [简日双语]", Subtitles: "简体", Seeders: &s10}},
	})
	if len(merged) != 1 || merged[0].Subtitles != "简体" || merged[0].Seeders == nil || *merged[0].Seeders != 50 {
		t.Fatalf("mergeReleases did not preserve CN subs + max seeders: %+v", merged)
	}

	// Mock anime_fetcher + external HTTP plugin + external exec plugin
	svc, _, accID := setupStage2Env(t)
	ctx := t.Context()

	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "detail": "http-ok"})
		case "/search":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []any{
					map[string]any{
						"title":      "Movie 2024 1080p WEB-DL [简中]",
						"magnet":     "magnet:?xt=urn:btih:1111111111111111111111111111111111111111",
						"size":       "2.0 GiB",
						"seeders":    42,
						"sub_source": "custom_http",
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(httpSrv.Close)

	svc.sourceTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.HasPrefix(r.URL.String(), httpSrv.URL) {
			return http.DefaultTransport.RoundTrip(r)
		}
		switch r.URL.Path {
		case "/api/health":
			return jsonResp(200, map[string]any{"status": "ok"}), nil
		case "/api/anilist/resolve":
			return jsonResp(200, map[string]any{"title": "Frieren"}), nil
		case "/api/search":
			return jsonResp(200, map[string]any{
				"results": []any{
					map[string]any{
						"title":   "[LoliHouse] Frieren - 01 [1080p][简繁]",
						"magnet":  "magnet:?xt=urn:btih:2222222222222222222222222222222222222222",
						"size":    "650 MiB",
						"seeders": 100,
					},
				},
			}), nil
		default:
			return jsonResp(404, map[string]any{"error": "not found"}), nil
		}
	})

	// Register HTTP plugin
	if _, err := svc.Execute(ctx, Request{
		Command: "source register",
		Account: accID,
		Params:  mustMarshal(sourceRegisterParams{Name: "my_http", Kind: "http", Target: httpSrv.URL, Categories: []string{"movie", "tv"}}),
	}); err != nil {
		t.Fatalf("source register http failed: %v", err)
	}

	// Register Exec plugin on non-Windows
	if runtime.GOOS != "windows" {
		script := filepath.Join(t.TempDir(), "plugin.sh")
		body := `#!/bin/sh
if [ "$1" = "health" ]; then
  echo '{"ok":true,"detail":"exec-ok"}'
else
  echo '{"results":[{"title":"Exec Movie 2024 4K","magnet":"magnet:?xt=urn:btih:3333333333333333333333333333333333333333","size":"4 GiB","seeders":9}]}'
fi
`
		if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Execute(ctx, Request{
			Command: "source register",
			Account: accID,
			Params:  mustMarshal(sourceRegisterParams{Name: "my_exec", Kind: "exec", Target: script, Categories: []string{"movie"}}),
		}); err != nil {
			t.Fatalf("source register exec failed: %v", err)
		}
	}

	// Health check
	hOut, err := svc.Execute(ctx, Request{Command: "source health", Account: accID})
	if err != nil || hOut.(map[string]any)["success"] != true {
		t.Fatalf("source health failed: %v %+v", err, hOut)
	}

	// Search across movie plugins (skips anime_fetcher)
	sOut, err := svc.Execute(ctx, Request{
		Command: "source search",
		Account: accID,
		Params:  mustMarshal(sourceSearchParams{Query: "Movie", Category: "movie"}),
	})
	if err != nil {
		t.Fatalf("source search movie failed: %v", err)
	}
	rels := sOut.(map[string]any)["results"].([]Release)
	if len(rels) == 0 {
		t.Fatalf("expected movie results from external plugin, got %+v", sOut)
	}

	// Anime resolve & health
	if _, err := svc.Execute(ctx, Request{Command: "anime resolve", Account: accID, Params: mustMarshal(animeResolveParams{Query: "Frieren"})}); err != nil {
		t.Fatalf("anime resolve failed: %v", err)
	}
	if _, err := svc.Execute(ctx, Request{Command: "anime health", Account: accID}); err != nil {
		t.Fatalf("anime health failed: %v", err)
	}
}

func TestSubscriptionsRSSAndRun(t *testing.T) {
	rssXML := `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel>
  <item>
    <title>[LoliHouse] Frieren - 13 [WebRip 1080p]</title>
    <enclosure url="https://mikanani.me/Download/20260101/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.torrent" length="524288000" type="application/x-bittorrent" />
    <pubDate>2026-01-01T12:00:00</pubDate>
  </item>
  <item>
    <title>[Other] Frieren - 13 [720p]</title>
    <enclosure url="magnet:?xt=urn:btih:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" length="300000000" />
    <pubDate>2026-01-01T13:00:00</pubDate>
  </item>
</channel></rss>`

	items, err := parseMikanRSS(rssXML, "1080p")
	if err != nil || len(items) != 1 || items[0].InfoHash != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Fatalf("parseMikanRSS failed: %v %+v", err, items)
	}

	svc, _, accID := setupStage2Env(t)
	ctx := t.Context()
	svc.sourceTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": {"application/xml"}},
			Body:       io.NopCloser(strings.NewReader(rssXML)),
		}, nil
	})

	// Add subscription with season=2, episode_offset=12 -> ep 13 becomes S02E01
	if _, err := svc.Execute(ctx, Request{
		Command: "sub add",
		Account: accID,
		Params: mustMarshal(subAddParams{
			ID:            "frieren_s2",
			Title:         "葬送的芙莉莲",
			TMDBID:        209867,
			RSSURL:        "https://mikan.example/rss",
			FilterKeyword: "1080p",
			Season:        intPtr(2),
			EpisodeOffset: intPtr(12),
			Year:          intPtr(2023),
		}),
	}); err != nil {
		t.Fatalf("sub add failed: %v", err)
	}

	// Dry-run sub run
	runOut, err := svc.Execute(ctx, Request{Command: "sub run", Account: accID, Commit: false, Params: mustMarshal(subRunParams{ID: "frieren_s2"})})
	if err != nil {
		t.Fatalf("sub run dry-run failed: %v", err)
	}
	resList := runOut.(map[string]any)["results"].([]map[string]any)
	epItems := resList[0]["items"].([]map[string]any)
	if len(epItems) != 1 || epItems[0]["status"] != "planned" || epItems[0]["tmdb_episode"] != 1 || epItems[0]["target_name"] != "葬送的芙莉莲 (2023) S02E01.mkv" {
		t.Fatalf("unexpected sub run dry-run: %+v", epItems)
	}

	// Record hash -> subsequent check shows 0 new items
	if _, err := svc.Execute(ctx, Request{
		Command: "sub record",
		Account: accID,
		Params:  mustMarshal(subRecordParams{ID: "frieren_s2", InfoHash: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Episode: intPtr(13)}),
	}); err != nil {
		t.Fatalf("sub record failed: %v", err)
	}
	chkOut, err := svc.Execute(ctx, Request{Command: "sub check", Account: accID, Params: mustMarshal(subIDParams{ID: "frieren_s2"})})
	if err != nil {
		t.Fatalf("sub check failed: %v", err)
	}
	chkRes := chkOut.(map[string]any)["results"].([]map[string]any)
	if chkRes[0]["new_count"].(int) != 0 {
		t.Fatalf("expected 0 new items after record, got %+v", chkRes[0])
	}
}

func TestEmbeddedEnglishSkills(t *testing.T) {
	t.Setenv("LITEPAN_CONFIG_DIR", t.TempDir())

	hasCJK := func(s string) bool {
		for _, r := range s {
			if unicode.Is(unicode.Han, r) {
				return true
			}
		}
		return false
	}

	mainSkill, err := readSkill("")
	if err != nil || !strings.Contains(mainSkill, "LitePan Built-In CLI") {
		t.Fatalf("readSkill main failed: %v", err)
	}
	if hasCJK(mainSkill) {
		t.Fatal("main SKILL.md must be 100% English")
	}
	if hasCJK(skillStubContent) {
		t.Fatal("skill stub must be 100% English")
	}

	refs := listSkillReferences()
	if len(refs) < 7 {
		t.Fatalf("expected >=7 skill references, got %d", len(refs))
	}
	for _, ref := range refs {
		content, err := readSkill(ref.Name)
		if err != nil || len(content) < 40 {
			t.Fatalf("readSkill(%q) failed: %v", ref.Name, err)
		}
		// All embedded docs except optional path examples like /新番 in subscription/local-env? Check no Chinese prose in embedded docs except cloud path example /新番 or /云下载.
		// Verify stub and main docs are clean English.
		if ref.Name == "organize" || ref.Name == "publish" || ref.Name == "upload" || ref.Name == "quirks" || ref.Name == "gateway" {
			if hasCJK(content) {
				t.Errorf("reference %q should remain pure English", ref.Name)
			}
		}
	}

	// Install canonical + check status
	root := filepath.Join(t.TempDir(), "skills")
	res, err := skillInstall(root, false, false)
	if err != nil || res["installed"] != true {
		t.Fatalf("skillInstall canonical failed: %v %+v", err, res)
	}
	st := skillStatus([]string{root})
	if st["ok"] != true || st["count"].(int) != 1 {
		t.Fatalf("skillStatus canonical failed: %+v", st)
	}

	// Install --stub --force + check status
	res2, err := skillInstall(root, true, true)
	if err != nil || res2["mode"] != "stub" {
		t.Fatalf("skillInstall stub failed: %v %+v", err, res2)
	}
	st2 := skillStatus([]string{root})
	if st2["ok"] != true {
		t.Fatalf("skillStatus stub failed: %+v", st2)
	}

	// Modify stub -> stale
	_ = os.WriteFile(filepath.Join(root, "litepan", "SKILL.md"), []byte(skillStubMarker+"\nmodified"), 0o644)
	st3 := skillStatus([]string{root})
	if st3["ok"] != false {
		t.Fatalf("expected stale skill status false, got %+v", st3)
	}
}

func TestConfigAuthAndStage34CLI(t *testing.T) {
	t.Setenv("LITEPAN_CONFIG_DIR", t.TempDir())
	t.Setenv("LITEPAN_HOST", "")
	t.Setenv("LITEPAN_ACCOUNT_ID", "1")

	// Server CLI config persistence
	svc, _, accID := setupStage2Env(t)
	ctx := t.Context()
	fb := "https://custom.fetcher.local/"
	va := 6
	cfgOut, err := svc.Execute(ctx, Request{
		Command: "config",
		Account: accID,
		Params:  mustMarshal(cliConfigParams{FetcherBase: &fb, VerifyAttempts: &va, AddIgnore: []string{"BDMV*", "Fonts"}}),
	})
	if err != nil {
		t.Fatalf("config set failed: %v", err)
	}
	cm := cfgOut.(map[string]any)
	if cm["fetcher_base"] != "https://custom.fetcher.local" || cm["verify_attempts"] != 6 {
		t.Fatalf("unexpected config out: %+v", cm)
	}

	// Mock remote login with 2FA flow
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.FormValue("challenge") == "" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data":    map[string]any{"two_factor_required": true, "challenge": "chal-1"},
			})
			return
		}
		if r.FormValue("code") != "123456" {
			w.WriteHeader(401)
			_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "message": "bad code"})
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "admin_session", Value: "sess-xyz"})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"data":    map[string]any{"username": "admin", "is_admin": true},
		})
	}))
	t.Cleanup(srv.Close)

	loginRes, err := runLoginWithClient(srv.URL, loginOpts{Username: "admin", Password: "secret", Code: "123456", Account: 2}, srv.Client())
	if err != nil || loginRes["success"] != true {
		t.Fatalf("runLoginWithClient failed: %v %+v", err, loginRes)
	}
	rc := loadRemoteConfig()
	if rc.Cookie != "sess-xyz" || rc.AccountID != 2 {
		t.Fatalf("remote.json not saved cleanly: %+v", rc)
	}
	if _, err := runLogoutClient(); err != nil {
		t.Fatalf("runLogoutClient failed: %v", err)
	}
	if loadRemoteConfig().Cookie != "" {
		t.Fatal("cookie not cleared by logout")
	}

	// Orca-style help check: borderless (no box-drawing chars or === dividers)
	for _, text := range []string{usage, helpFor("organize"), helpFor("source"), helpFor("sub"), helpFor("skill")} {
		for _, bad := range []string{"┌", "┐", "└", "┘", "│", "───", "==="} {
			if strings.Contains(text, bad) {
				t.Errorf("help text should stay borderless Orca-style, found %q", bad)
			}
		}
	}

	// Phase 3 & 4 CLI parsing
	valid := [][]string{
		{"scan", "/Animate", "--untagged-only", "--summary", "-d", "2"},
		{"doctor", "/Animate", "/Movie", "--verify-tmdb", "-s", "info"},
		{"intake", "/Incoming", "--show-skipped", "--min-size-mb", "10", "--no-descend"},
		{"explain", "[Group] Show - 01.mkv", "--name"},
		{"tmdb", "search", "Frieren", "--type", "tv", "--year", "2023", "--translations", "-n", "5"},
		{"tmdb", "show", "209867", "-t", "tv", "--no-titles"},
		{"tmdb", "season", "209867", "1", "--lang", "zh-CN"},
		{"tmdb", "name", "209867", "-s", "1", "--ext", ".mkv"},
		{"tmdb", "langs"},
		{"tmdb", "login", "--token", "abc"},
		{"organize", "plan", "/Incoming", "-o", "/tmp/p.json", "--only-untagged"},
		{"organize", "validate", "/tmp/p.json"},
		{"organize", "apply", "/tmp/p.json", "--commit", "--publish", "--detach", "--no-verify"},
		{"organize", "journal", "-n", "10"},
		{"source", "list"},
		{"source", "enable", "anime_fetcher"},
		{"source", "disable", "anime_fetcher"},
		{"source", "set", "anime_fetcher", "sort_by=date", "--unset", "base"},
		{"source", "register", "custom", "--kind", "http", "--target", "https://ex.com", "--categories", "movie,tv"},
		{"source", "unregister", "custom"},
		{"source", "health"},
		{"source", "search", "Frieren", "-c", "anime", "-p", "anime_fetcher", "--page", "2", "--raw"},
		{"anime", "search", "Frieren", "-s", "nyaa", "--sort-by", "quality", "--filter", "resolution=1080p"},
		{"anime", "resolve", "Frieren"},
		{"anime", "health"},
		{"sub", "list"},
		{"sub", "add", "s1", "--title", "Frieren", "--tmdb", "209867", "--rss", "https://ex/rss", "--season", "2", "--episode-offset", "12", "--filter", "1080p", "--dest", "/Airing"},
		{"sub", "remove", "s1"},
		{"sub", "check", "s1", "--proxy", "http://127.0.0.1:7890"},
		{"sub", "run", "s1", "--commit", "--publish", "--detach"},
		{"sub", "record", "s1", "--hash", "aaaa", "--ep", "13"},
		{"skill", "list"},
		{"skill", "install", "/tmp/skills", "--stub", "--force"},
		{"skill", "status", "--root", "/tmp/skills"},
		{"login", "--host", "https://pan.example.com", "-u", "admin", "-p", "pw", "--code", "123456"},
		{"logout"},
		{"config", "--set-fetcher", "https://f.ex", "--add-ignore", "BDMV*", "--clear-host"},
	}
	for _, argv := range valid {
		if _, err := parseCLI(argv); err != nil {
			t.Errorf("parseCLI(%v) failed: %v", argv, err)
		}
	}

	invalid := [][]string{
		{"doctor", "-s", "critical"},
		{"tmdb", "show", "notanid"},
		{"organize", "apply"},
		{"source", "set", "anime_fetcher", "badarg"},
		{"sub", "add", "s1", "--title", "MissingRSS", "--tmdb", "123"},
		{"skill", "unknown"},
	}
	for _, argv := range invalid {
		if _, err := parseCLI(argv); err == nil {
			t.Errorf("parseCLI(%v) unexpectedly succeeded", argv)
		}
	}

	// Exit codes
	if exitCodeForData("doctor", mustMarshal(map[string]any{"counts": map[string]any{"error": 1}})) != 1 {
		t.Error("expected doctor error exit code 1")
	}
	if exitCodeForData("organize apply", mustMarshal(map[string]any{"ok": true, "projected": map[string]any{"conflict_count": 2}})) != 1 {
		t.Error("expected organize apply conflict exit code 1")
	}
	if exitCodeForData("source search", mustMarshal(map[string]any{"success": false})) != 1 {
		t.Error("expected source search failure exit code 1")
	}
	if exitCodeForData("sub run", mustMarshal(map[string]any{"failed": true})) != 1 {
		t.Error("expected sub run failure exit code 1")
	}
}
