package builtin

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"

	"litepan/internal/domain"
)

// ---------- Media Library Scan & Doctor ----------

type SeasonNode struct {
	Path         string         `json:"path"`
	Name         string         `json:"name"`
	SeasonNumber *int           `json:"season_number"`
	FileCount    int            `json:"file_count"`
	Files        []EpisodeGuess `json:"files"`
}

type ShowNode struct {
	Path        string         `json:"path"`
	ID          string         `json:"id"`
	Parsed      ShowDir        `json:"-"`
	Seasons     []SeasonNode   `json:"seasons,omitempty"`
	LooseFiles  []EpisodeGuess `json:"loose_files,omitempty"`
	OtherDirs   []string       `json:"other_subdirs,omitempty"`
	VideoCount  int            `json:"video_count"`
	SeasonCount int            `json:"season_count"`
}

func (n ShowNode) toMap(includeFiles bool) map[string]any {
	out := map[string]any{
		"path":         n.Path,
		"id":           n.ID,
		"raw":          n.Parsed.Raw,
		"title":        n.Parsed.Title,
		"year":         n.Parsed.Year,
		"tmdb_id":      n.Parsed.TMDBID,
		"tagged":       n.Parsed.Tagged,
		"video_count":  n.VideoCount,
		"season_count": n.SeasonCount,
	}
	if includeFiles {
		out["seasons"] = n.Seasons
		out["loose_files"] = n.LooseFiles
		if len(n.OtherDirs) > 0 {
			out["other_subdirs"] = n.OtherDirs
		}
	}
	return out
}

type LibraryScan struct {
	Path       string
	Shows      []ShowNode
	LooseFiles []EpisodeGuess
	Ignored    []string
}

func (ls LibraryScan) toMap(includeFiles bool) map[string]any {
	shows := make([]map[string]any, 0, len(ls.Shows))
	for _, s := range ls.Shows {
		shows = append(shows, s.toMap(includeFiles))
	}
	out := map[string]any{
		"library":     ls.Path,
		"show_count":  len(ls.Shows),
		"shows":       shows,
		"loose_files": ls.LooseFiles,
	}
	if len(ls.Ignored) > 0 {
		out["ignored"] = ls.Ignored
	}
	return out
}

func isIgnoredDir(name string, patterns []string) bool {
	for _, pat := range patterns {
		if ok, _ := path.Match(pat, name); ok {
			return true
		}
	}
	return false
}

func (s *Service) scanLibrary(ctx context.Context, acc *domain.Account, libraryPath string, depth int, refresh bool, ignore []string) (LibraryScan, error) {
	if depth <= 0 {
		depth = 3
	}
	root, err := s.resolvePath(ctx, acc, libraryPath, refresh)
	if err != nil {
		return LibraryScan{}, err
	}
	entries, err := s.Files.List(ctx, acc.ID, root.ID, refresh)
	if err != nil {
		return LibraryScan{}, err
	}
	scan := LibraryScan{Path: root.Path, Shows: []ShowNode{}, LooseFiles: []EpisodeGuess{}}
	for _, item := range entries {
		itemPath := joinPath(root.Path, item.Name)
		if item.IsDir && isIgnoredDir(item.Name, ignore) {
			scan.Ignored = append(scan.Ignored, itemPath)
			continue
		}
		if !item.IsDir {
			scan.LooseFiles = append(scan.LooseFiles, guessEpisode(item.Name))
			continue
		}
		show := ShowNode{
			Path:       itemPath,
			ID:         item.ID,
			Parsed:     parseShowDir(item.Name),
			Seasons:    []SeasonNode{},
			LooseFiles: []EpisodeGuess{},
		}
		if depth >= 2 {
			children, err := s.Files.List(ctx, acc.ID, item.ID, refresh)
			if err != nil {
				return LibraryScan{}, err
			}
			for _, child := range children {
				childPath := joinPath(show.Path, child.Name)
				if !child.IsDir {
					g := guessEpisode(child.Name)
					show.LooseFiles = append(show.LooseFiles, g)
					if g.Kind == "video" {
						show.VideoCount++
					}
					continue
				}
				sn := parseSeasonDir(child.Name)
				if sn == nil {
					show.OtherDirs = append(show.OtherDirs, childPath)
					continue
				}
				season := SeasonNode{Path: childPath, Name: child.Name, SeasonNumber: sn, Files: []EpisodeGuess{}}
				if depth >= 3 {
					leaves, err := s.Files.List(ctx, acc.ID, child.ID, refresh)
					if err != nil {
						return LibraryScan{}, err
					}
					for _, leaf := range leaves {
						if !leaf.IsDir {
							g := guessEpisode(leaf.Name)
							season.Files = append(season.Files, g)
							if g.Kind == "video" {
								show.VideoCount++
							}
						}
					}
					season.FileCount = len(season.Files)
				}
				show.Seasons = append(show.Seasons, season)
			}
			sort.Slice(show.Seasons, func(i, j int) bool {
				si, sj := show.Seasons[i].SeasonNumber, show.Seasons[j].SeasonNumber
				if si == nil && sj == nil {
					return show.Seasons[i].Name < show.Seasons[j].Name
				}
				if si == nil {
					return false
				}
				if sj == nil {
					return true
				}
				return *si < *sj
			})
			show.SeasonCount = len(show.Seasons)
		}
		scan.Shows = append(scan.Shows, show)
	}
	sort.Slice(scan.Shows, func(i, j int) bool { return scan.Shows[i].Path < scan.Shows[j].Path })
	return scan, nil
}

type scanParams struct {
	Library      string   `json:"library"`
	Depth        int      `json:"depth,omitempty"`
	UntaggedOnly bool     `json:"untagged_only,omitempty"`
	Summary      bool     `json:"summary,omitempty"`
	Ignore       []string `json:"ignore,omitempty"`
}

func (s *Service) mediaScan(ctx context.Context, r Request) (any, error) {
	acc, err := s.activeAccount(ctx, r.Account)
	if err != nil {
		return nil, err
	}
	var p scanParams
	if err := decodeParams(r.Params, &p); err != nil || strings.TrimSpace(p.Library) == "" {
		return nil, errors.New("scan 需要提供媒体库路径")
	}
	if p.Depth <= 0 {
		p.Depth = 3
	}
	ignore := p.Ignore
	if len(ignore) == 0 {
		ignore = s.loadCLIConfig(ctx).IgnoreDirs
	}
	res, err := s.scanLibrary(ctx, acc, p.Library, p.Depth, r.Refresh, ignore)
	if err != nil {
		return nil, err
	}
	if p.UntaggedOnly {
		var filtered []ShowNode
		for _, sh := range res.Shows {
			if !sh.Parsed.Tagged {
				filtered = append(filtered, sh)
			}
		}
		res.Shows = filtered
	}
	return res.toMap(!p.Summary && p.Depth >= 2), nil
}

// ---------- Doctor ----------

type DoctorIssue struct {
	Kind     string         `json:"kind"`
	Severity string         `json:"severity"` // error | warn | info
	Message  string         `json:"message"`
	Paths    []string       `json:"paths"`
	Hint     string         `json:"hint,omitempty"`
	Data     map[string]any `json:"data,omitempty"`
}

func severityRank(s string) int {
	switch s {
	case "error":
		return 0
	case "warn":
		return 1
	case "info":
		return 2
	default:
		return 3
	}
}

func diagnoseScans(scans []LibraryScan) []DoctorIssue {
	issues := []DoctorIssue{}
	byTMDB := map[int][]ShowNode{}
	for _, sc := range scans {
		for _, sh := range sc.Shows {
			if sh.Parsed.TMDBID != nil {
				byTMDB[*sh.Parsed.TMDBID] = append(byTMDB[*sh.Parsed.TMDBID], sh)
			}
		}
	}
	tmdbIDs := make([]int, 0, len(byTMDB))
	for id := range byTMDB {
		tmdbIDs = append(tmdbIDs, id)
	}
	sort.Ints(tmdbIDs)

	for _, tid := range tmdbIDs {
		shows := byTMDB[tid]
		if len(shows) < 2 {
			continue
		}
		byLib := map[string][]ShowNode{}
		for _, sh := range shows {
			lib, _ := splitParent(sh.Path)
			byLib[lib] = append(byLib[lib], sh)
		}
		libs := make([]string, 0, len(byLib))
		for l := range byLib {
			libs = append(libs, l)
		}
		sort.Strings(libs)

		for _, lib := range libs {
			group := byLib[lib]
			if len(group) < 2 {
				continue
			}
			titles := make([]string, 0, len(group))
			paths := make([]string, 0, len(group))
			yearSet := map[int]bool{}
			cands := make([]map[string]any, 0, len(group))
			for _, g := range group {
				titles = append(titles, g.Parsed.Title)
				paths = append(paths, g.Path)
				if g.Parsed.Year != nil {
					yearSet[*g.Parsed.Year] = true
				}
				cands = append(cands, map[string]any{"path": g.Path, "title": g.Parsed.Title, "video_count": g.VideoCount})
			}
			years := make([]int, 0, len(yearSet))
			for y := range yearSet {
				years = append(years, y)
			}
			sort.Ints(years)
			issues = append(issues, DoctorIssue{
				Kind:     "suspected_split",
				Severity: "warn",
				Message:  fmt.Sprintf("tmdb-%d 在 %s 下对应 %d 个目录：%s", tid, lib, len(group), strings.Join(titles, " / ")),
				Paths:    paths,
				Hint:     "可能是译名抖动导致的分裂，也可能是 movie/tv 命名空间撞号（两者是不同作品）。加 --verify-tmdb 去 TMDB 求证后再下结论，切勿直接合并",
				Data:     map[string]any{"tmdb_id": tid, "distinct_years": years, "candidates": cands},
			})
		}
		if len(byLib) > 1 {
			paths := make([]string, 0, len(shows))
			for _, sh := range shows {
				paths = append(paths, sh.Path)
			}
			issues = append(issues, DoctorIssue{
				Kind:     "cross_library_duplicate",
				Severity: "info",
				Message:  fmt.Sprintf("tmdb-%d（%s）同时存在于 %d 个库", tid, shows[0].Parsed.Title, len(byLib)),
				Paths:    paths,
				Hint:     "若是「新番」与归档库并存则属正常，可忽略",
				Data:     map[string]any{"tmdb_id": tid, "libraries": libs},
			})
		}
	}

	for _, sc := range scans {
		for _, sh := range sc.Shows {
			for _, se := range sh.Seasons {
				byEp := map[int][]EpisodeGuess{}
				for _, g := range se.Files {
					if g.Kind == "video" && g.Episode != nil {
						byEp[*g.Episode] = append(byEp[*g.Episode], g)
					}
				}
				eps := make([]int, 0, len(byEp))
				for ep := range byEp {
					eps = append(eps, ep)
				}
				sort.Ints(eps)
				for _, ep := range eps {
					files := byEp[ep]
					if len(files) < 2 {
						continue
					}
					var unlabeled []EpisodeGuess
					var versions []string
					for _, f := range files {
						if f.Version == "" {
							unlabeled = append(unlabeled, f)
						} else {
							versions = append(versions, f.Version)
						}
					}
					if len(unlabeled) > 1 {
						paths := make([]string, 0, len(unlabeled))
						for _, f := range unlabeled {
							paths = append(paths, joinPath(se.Path, f.Name))
						}
						issues = append(issues, DoctorIssue{
							Kind:     "ambiguous_duplicate",
							Severity: "error",
							Message:  fmt.Sprintf("%s 第 %d 集有 %d 个文件都没有版本标签，Emby 无从区分", se.Path, ep, len(unlabeled)),
							Paths:    paths,
							Hint:     "给其中一个加版本标签，如 `… S01E25 - Shroud.mkv`",
							Data:     map[string]any{"episode": ep},
						})
					} else {
						paths := make([]string, 0, len(files))
						for _, f := range files {
							paths = append(paths, joinPath(se.Path, f.Name))
						}
						vdisp := strings.Join(versions, " / ")
						if vdisp == "" {
							vdisp = "(无标签)"
						}
						issues = append(issues, DoctorIssue{
							Kind:     "multi_version",
							Severity: "info",
							Message:  fmt.Sprintf("%s 第 %d 集保留了 %d 个版本：%s", se.Path, ep, len(files), vdisp),
							Paths:    paths,
							Hint:     "有意保留多版本时属正常；Emby 会在同一集下提供版本切换",
							Data:     map[string]any{"episode": ep, "versions": versions},
						})
					}
				}
			}
			if !sh.Parsed.Tagged {
				issues = append(issues, DoctorIssue{
					Kind:     "missing_tmdb_tag",
					Severity: "warn",
					Message:  fmt.Sprintf("%s 没有 {tmdb-xxx} 标签", sh.Path),
					Paths:    []string{sh.Path},
					Hint:     "用 `litepan tmdb search` 定位后改名补标签，否则整理与刮削都会反复重试",
					Data:     map[string]any{"title": sh.Parsed.Title, "year": sh.Parsed.Year},
				})
			}
			if sh.VideoCount == 0 && len(sh.Seasons) == 0 && len(sh.OtherDirs) == 0 {
				issues = append(issues, DoctorIssue{
					Kind:     "empty_show",
					Severity: "warn",
					Message:  fmt.Sprintf("%s 里没有视频文件", sh.Path),
					Paths:    []string{sh.Path},
					Hint:     "可能是上次移动后残留的空目录",
				})
			}
			var looseVideos []string
			for _, lf := range sh.LooseFiles {
				if lf.Kind == "video" {
					looseVideos = append(looseVideos, lf.Name)
				}
			}
			if len(looseVideos) > 0 && len(sh.Seasons) > 0 {
				sample := looseVideos
				if len(sample) > 10 {
					sample = sample[:10]
				}
				issues = append(issues, DoctorIssue{
					Kind:     "loose_episodes",
					Severity: "warn",
					Message:  fmt.Sprintf("%s 已有 Season 目录，但根下还散着 %d 个视频", sh.Path, len(looseVideos)),
					Paths:    []string{sh.Path},
					Hint:     "把散落分集归进对应 Season 目录",
					Data:     map[string]any{"files": sample},
				})
			}
		}
		for _, lf := range sc.LooseFiles {
			if lf.Kind == "video" {
				issues = append(issues, DoctorIssue{
					Kind:     "loose_file_in_library",
					Severity: "warn",
					Message:  fmt.Sprintf("%s 根下直接散着视频文件 %s", sc.Path, lf.Name),
					Paths:    []string{joinPath(sc.Path, lf.Name)},
					Hint:     "应归入某个作品目录",
				})
			}
		}
	}

	sortIssues(issues)
	return issues
}

func sortIssues(issues []DoctorIssue) {
	sort.Slice(issues, func(i, j int) bool {
		ri, rj := severityRank(issues[i].Severity), severityRank(issues[j].Severity)
		if ri != rj {
			return ri < rj
		}
		if issues[i].Kind != issues[j].Kind {
			return issues[i].Kind < issues[j].Kind
		}
		return issues[i].Message < issues[j].Message
	})
}

func verifySplitIssues(ctx context.Context, issues []DoctorIssue, lookup func(context.Context, int) (map[string]any, map[string]any)) []DoctorIssue {
	out := make([]DoctorIssue, 0, len(issues))
	for _, iss := range issues {
		if iss.Kind != "suspected_split" {
			out = append(out, iss)
			continue
		}
		tid, _ := iss.Data["tmdb_id"].(int)
		movie, tv := lookup(ctx, tid)
		cands, _ := iss.Data["candidates"].([]map[string]any)
		namespaceOf := func(title string) string {
			var hits []string
			for _, pair := range []struct {
				kind string
				data map[string]any
			}{{"movie", movie}, {"tv", tv}} {
				if pair.data == nil {
					continue
				}
				names := map[string]bool{
					strings.TrimSpace(asStr(pair.data["title"])):          true,
					strings.TrimSpace(asStr(pair.data["original_title"])): true,
				}
				if tr, ok := pair.data["translations"].(map[string]string); ok {
					for _, v := range tr {
						names[strings.TrimSpace(v)] = true
					}
				}
				if names[strings.TrimSpace(title)] {
					hits = append(hits, pair.kind)
				}
			}
			if len(hits) == 1 {
				return hits[0]
			}
			return ""
		}

		matched := map[string]string{}
		distinct := map[string]bool{}
		titles := make([]string, 0, len(cands))
		for _, c := range cands {
			t := asStr(c["title"])
			p := asStr(c["path"])
			titles = append(titles, t)
			ns := namespaceOf(t)
			matched[p] = ns
			if ns != "" {
				distinct[ns] = true
			}
		}

		if movie != nil && tv != nil && len(distinct) > 1 {
			iss.Kind = "tmdb_type_collision"
			iss.Severity = "error"
			iss.Message = fmt.Sprintf("tmdb-%d 同时存在 movie 与 tv 两个不同作品，目录 %s 分属两边", tid, strings.Join(titles, " / "))
			iss.Hint = "这不是分裂，是 movie/tv 命名空间撞号——合并会毁数据。给其中一方换用正确的 TMDB ID，或在目录名里区分类型"
			iss.Data["namespace_match"] = matched
			iss.Data["movie_title"] = asStr(movie["title"])
			iss.Data["tv_title"] = asStr(tv["title"])
		} else {
			iss.Kind = "split_show"
			iss.Severity = "error"
			canonical := asStr(tv["title"])
			ns := "tv"
			if canonical == "" && movie != nil {
				canonical = asStr(movie["title"])
				ns = "movie"
			}
			iss.Message = fmt.Sprintf("tmdb-%d（%s）在同一个库下裂成 %d 个目录：%s", tid, canonical, len(cands), strings.Join(titles, " / "))
			iss.Hint = fmt.Sprintf("已确认是同一作品。以「%s」为规范目录归并，再删空目录", canonical)
			iss.Data["canonical_title"] = canonical
			iss.Data["namespace"] = ns
		}
		out = append(out, iss)
	}
	sortIssues(out)
	return out
}

type doctorParams struct {
	Libraries  []string `json:"libraries,omitempty"`
	Severity   string   `json:"severity,omitempty"`
	Ignore     []string `json:"ignore,omitempty"`
	VerifyTMDB bool     `json:"verify_tmdb,omitempty"`
}

func (s *Service) mediaDoctor(ctx context.Context, r Request) (any, error) {
	acc, err := s.activeAccount(ctx, r.Account)
	if err != nil {
		return nil, err
	}
	var p doctorParams
	_ = decodeParams(r.Params, &p)
	if p.Severity == "" {
		p.Severity = "warn"
	}
	ignore := p.Ignore
	if len(ignore) == 0 {
		ignore = s.loadCLIConfig(ctx).IgnoreDirs
	}
	targets := p.Libraries
	if len(targets) == 0 {
		rootID, err := s.accountRoot(acc)
		if err != nil {
			return nil, err
		}
		entries, err := s.Files.List(ctx, acc.ID, rootID, r.Refresh)
		if err != nil {
			return nil, err
		}
		for _, it := range entries {
			if it.IsDir && !isIgnoredDir(it.Name, ignore) {
				targets = append(targets, "/"+it.Name)
			}
		}
	}
	scans := make([]LibraryScan, 0, len(targets))
	for _, lib := range targets {
		sc, err := s.scanLibrary(ctx, acc, lib, 3, r.Refresh, ignore)
		if err != nil {
			return nil, err
		}
		scans = append(scans, sc)
	}
	issues := diagnoseScans(scans)
	if p.VerifyTMDB {
		client, err := s.newTMDBClient("")
		if err != nil {
			return nil, err
		}
		cacheNS := map[int][2]map[string]any{}
		issues = verifySplitIssues(ctx, issues, func(ctx context.Context, tid int) (map[string]any, map[string]any) {
			if cached, ok := cacheNS[tid]; ok {
				return cached[0], cached[1]
			}
			mv, _ := client.show(ctx, tid, "movie", true)
			tv, _ := client.show(ctx, tid, "tv", true)
			cacheNS[tid] = [2]map[string]any{mv, tv}
			return mv, tv
		})
	}
	threshold := severityRank(p.Severity)
	filtered := make([]DoctorIssue, 0, len(issues))
	counts := map[string]int{}
	for _, iss := range issues {
		if severityRank(iss.Severity) <= threshold {
			filtered = append(filtered, iss)
			counts[iss.Severity]++
		}
	}
	return map[string]any{
		"libraries":   targets,
		"counts":      counts,
		"issue_count": len(filtered),
		"issues":      filtered,
	}, nil
}

// ---------- Intake Triage & Explain ----------

var (
	spamPrefixes = []*regexp.Regexp{
		regexp.MustCompile(`(?i)^欢迎访问[_\-\s]*[\w.]+\.(?:com|net|xyz|cc|org)[_\-\s]*(?:原创首发)?[_\-\s]*@?`),
		regexp.MustCompile(`(?i)^\[?(?:www\.)?[\w-]+\.(?:com|net|xyz|cc|org|me|tv)\]?[@\-_]\s*`),
		regexp.MustCompile(`(?i)^[\w-]+\.(?:com|net|xyz|cc|org)@`),
		regexp.MustCompile(`(?i)^\[[^\]]*(?:高清网|资源|论坛)[^\]]*\]`),
	}
	reLeadingGroup  = regexp.MustCompile(`^[\[【]([^\]】]{1,40})[\]】]\s*`)
	reTrailingGroup = regexp.MustCompile(`[-–]\s*([A-Za-z0-9_.]{2,20})$`)
	reReleaseTokens = regexp.MustCompile(`(?i)\b(REMASTERED|REMUX|Blu-?Ray|BDRip|BDMV|WEB-?DL|WEBRip|HDTV|DVDRip|DVD|UHD|4k|2160p|1080[pi]|720p|480p|MPEG2|LPCM|DIY|Baha|CR|B-Global|JPN|JAPANESE|EUR|USA|CHT|CHS|UC|MA|Atmos|TrueHD)\b`)
	reChannelTokens = regexp.MustCompile(`\b\d\.\d\b`)
	reResTokens     = regexp.MustCompile(`(?i)\(?\s*\d{3,4}\s*[xX×]\s*\d{3,4}\s*\)?|\b(?:MP4|MKV|AVI|MOV|TS|M2TS|WMV|RMVB|ISO)\b`)
	reSoftwareHint  = regexp.MustCompile(`(?i)\b(ubuntu|debian|centos|fedora|windows|win(?:7|10|11)|macos|office|adobe|photoshop|illustrator|premiere|lightroom|autocad|x64|amd64|arm64|dvd_u_\d+)\b`)
	reStudioCode    = regexp.MustCompile(`(?i)^(?:FC2[-_]PPV[-_]\d{5,}|fc\d{6,}|[A-Za-z]{2,6}[-_]?\d{2,5}(?:[-_]?(?:UC|CH|ch|C))?)$`)
	reCodePart      = regexp.MustCompile(`[-_\s]\d{1,2}$`)
	reTorrentHint   = regexp.MustCompile(`(?i)种子|torrent`)
	reOrderPrefix   = regexp.MustCompile(`^\s*\d{1,2}\s*[.、]\s*`)
	reTitleSplit    = regexp.MustCompile(`(?i)[、,／/]|\bA\.?K\.?A\.?\b`)
	reCJK           = regexp.MustCompile(`[\p{Han}\p{Hiragana}\p{Katakana}]`)
	reLatinRun      = regexp.MustCompile(`[A-Za-z][A-Za-z0-9''!:.\- ]{2,}`)
	reCRCBlock      = regexp.MustCompile(`^[\[【][0-9A-Fa-f]{8}[\]】]$`)
	reCJKNoise      = regexp.MustCompile(`国粤语|国语|粤语|日语|英语|双语|中字|中英|简繁|简体|繁體|繁体|内嵌|内封|外挂|字幕|无水印|未删减|高码|重制版|修复`)
	reMidBracket    = regexp.MustCompile(`[\[【][^\]】]{1,40}[\]】]`)
	reNormKey       = regexp.MustCompile(`[^0-9a-z\p{Han}\p{Hiragana}\p{Katakana}]+`)
	reYearBare      = regexp.MustCompile(`\(?\b(?:19|20)\d{2}\b\)?`)
	reSeasonWordQ   = regexp.MustCompile(`(?i)\bSeason\s*\d{1,2}\b`)
	reSeasonCNQ     = regexp.MustCompile(`第\s*[\d一二三四五六七八九十]{1,3}\s*[季期话話集]`)
	reEndDashEp     = regexp.MustCompile(`\s[-–]\s*\d{1,4}(?:v\d)?\s*$`)
	reEndNumEp      = regexp.MustCompile(`\s\d{1,4}\s*$`)
	reEmptyParen    = regexp.MustCompile(`[（(]\s*[）)]`)
	reDotsUnder     = regexp.MustCompile(`[._]+`)
	reSepNorm       = regexp.MustCompile(`[._\-]+`)
	reStripLatin    = regexp.MustCompile(`[A-Za-z0-9''!:.\-]+`)
	reStripNonCJK   = regexp.MustCompile(`[A-Za-z0-9''!:.\-_\[\]()]+`)

	archiveExts = map[string]bool{".zip": true, ".rar": true, ".7z": true, ".tar": true, ".gz": true}
)

func isNoiseBlock(block string) bool {
	inner := strings.TrimSpace(strings.Trim(block, "[]【】"))
	if inner == "" || reCRCBlock.MatchString(block) {
		return true
	}
	for _, pat := range []*regexp.Regexp{reQuality, reReleaseTokens, reLang, reResTokens, reCJKNoise} {
		if pat.MatchString(inner) {
			return true
		}
	}
	if reCJK.MatchString(inner) {
		return false
	}
	return true
}

type stripStep struct {
	Stage  string `json:"stage"`
	Before string `json:"before"`
	After  string `json:"after"`
}

func stripNoise(name string, collectTrace bool) (string, []string, []stripStep) {
	var removed []string
	var trace []stripStep
	stem, ext := splitExt(name)
	if ext != "" {
		removed = append(removed, ext)
	}
	text := stem
	note := func(stage, before string) {
		if collectTrace && before != text {
			trace = append(trace, stripStep{Stage: stage, Before: before, After: text})
		}
	}
	note("脱扩展名", name)

	before := text
	if m := reOrderPrefix.FindString(text); m != "" {
		removed = append(removed, strings.TrimSpace(m))
		text = text[len(m):]
	}
	note("剥观看顺序前缀", before)

	before = text
	for _, pat := range spamPrefixes {
		if m := pat.FindString(text); m != "" {
			removed = append(removed, strings.TrimSpace(m))
			text = strings.Replace(text, m, "", 1)
		}
	}
	note("剥垃圾站点前缀", before)

	before = text
	if m := reLeadingGroup.FindString(text); m != "" {
		removed = append(removed, strings.TrimSpace(m))
		text = text[len(m):]
	}
	note("剥发布组标签", before)

	before = text
	text = reMidBracket.ReplaceAllStringFunc(text, func(block string) string {
		if isNoiseBlock(block) {
			removed = append(removed, block)
			return " "
		}
		return block
	})
	note("剥噪声括号块（带中文且无技术标记的保留）", before)

	before = text
	for _, pat := range []*regexp.Regexp{reQuality, reReleaseTokens, reLang, reChannelTokens, reResTokens} {
		for _, m := range pat.FindAllString(text, -1) {
			removed = append(removed, m)
		}
		text = pat.ReplaceAllString(text, " ")
	}
	note("剥画质/片源/语言/分辨率标记", before)

	before = text
	trimmed := strings.TrimSpace(text)
	if m := reTrailingGroup.FindString(trimmed); m != "" {
		removed = append(removed, strings.TrimSpace(m))
		text = strings.TrimSuffix(trimmed, m)
	}
	note("剥结尾发布组后缀", before)

	before = text
	text = reDotsUnder.ReplaceAllString(text, " ")
	text = reEmptyParen.ReplaceAllString(text, " ")
	text = reMultiSpace.ReplaceAllString(text, " ")
	text = strings.Trim(text, " -–—+·（）()")
	note("分隔符归一", before)
	return text, removed, trace
}

func queryCandidates(name string) []string {
	cleaned, _, _ := stripNoise(name, false)
	base := cleaned
	base = reYearBare.ReplaceAllString(base, " ")
	base = reSeasonWordQ.ReplaceAllString(base, " ")
	base = reSeasonHintS.ReplaceAllString(base, " ")
	base = reSeasonCNQ.ReplaceAllString(base, " ")
	base = reEndDashEp.ReplaceAllString(base, " ")
	base = reEndNumEp.ReplaceAllString(base, " ")
	base = strings.Trim(reMultiSpace.ReplaceAllString(base, " "), " -–—·")

	var out []string
	seen := map[string]bool{}
	add := func(v string) {
		v = strings.Trim(v, " -–—·:：")
		if len([]rune(v)) >= 2 && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	parts := reTitleSplit.Split(base, -1)
	if len(parts) > 1 {
		for _, p := range parts {
			add(p)
		}
	}
	add(base)
	if reCJK.MatchString(base) {
		for _, chunk := range strings.Fields(reStripLatin.ReplaceAllString(base, " ")) {
			add(chunk)
		}
	}
	for _, m := range reLatinRun.FindAllString(base, -1) {
		add(m)
	}
	if len(out) > 6 {
		out = out[:6]
	}
	return out
}

func titleConfidence(name, cleaned string, queries []string) (string, []string) {
	var reasons []string
	head := ""
	if len(queries) > 0 {
		head = strings.TrimSpace(queries[0])
	}
	if cleaned == "" {
		reasons = append(reasons, "清洗后什么都没剩下")
	}
	if head != "" && numeric.MatchString(head) {
		reasons = append(reasons, "首选候选词是纯数字，多半是集号被误当标题")
	}
	if head != "" && len([]rune(head)) <= 2 {
		reasons = append(reasons, "首选候选词过短，可能剥过头了")
	}
	stem, _ := splitExt(name)
	if len([]rune(stem)) > 0 && len([]rune(cleaned)) > 0 && float64(len([]rune(cleaned))) < float64(len([]rune(stem)))*0.25 {
		pct := 100 - int(float64(len([]rune(cleaned)))/float64(len([]rune(stem)))*100)
		reasons = append(reasons, fmt.Sprintf("清洗掉了原名的 %d%%，剥离幅度偏大", pct))
	}
	if len(queries) == 0 {
		reasons = append(reasons, "没有产出任何候选搜索词")
	}
	if len(reasons) > 0 {
		return "low", reasons
	}
	return "ok", nil
}

func classifyIntakeFlags(name string, parsed EpisodeGuess, cleaned string) []string {
	var flags []string
	stem, ext := splitExt(name)
	norm := reSepNorm.ReplaceAllString(name, " ")
	if reSoftwareHint.MatchString(norm) {
		flags = append(flags, "likely_software")
	}
	codeBase := reCodePart.ReplaceAllString(strings.TrimSpace(cleaned), "")
	if reStudioCode.MatchString(strings.TrimSpace(stem)) || reStudioCode.MatchString(codeBase) {
		flags = append(flags, "studio_code")
	}
	if archiveExts[ext] {
		flags = append(flags, "archive")
	}
	if reTorrentHint.MatchString(name) {
		flags = append(flags, "torrent_related")
	}
	if parsed.Kind == "subtitle" {
		flags = append(flags, "subtitle")
	}
	for _, f := range flags {
		if f == "likely_software" || f == "studio_code" || f == "archive" || f == "torrent_related" {
			flags = append(flags, "unlikely_tmdb")
			break
		}
	}
	if cleaned == "" {
		flags = append(flags, "no_title_left")
	}
	if parsed.Episode != nil {
		flags = append(flags, "has_episode")
	}
	if parsed.SeasonHint != nil {
		flags = append(flags, "has_season_hint")
	}
	return flags
}

type intakeItem struct {
	Path       string
	ID         string
	Name       string
	IsDir      bool
	Size       int64
	Parsed     EpisodeGuess
	Cleaned    string
	Noise      []string
	Queries    []string
	Year       *int
	Flags      []string
	MediaPath  string
	MediaID    string
	MediaName  string
	Companions []string
}

func (it intakeItem) sourcePath() string {
	if it.MediaPath != "" {
		return it.MediaPath
	}
	return it.Path
}

func (it intakeItem) toMap() map[string]any {
	out := map[string]any{
		"path":             it.Path,
		"id":               it.ID,
		"name":             it.Name,
		"is_dir":           it.IsDir,
		"size":             it.Size,
		"year":             it.Year,
		"cleaned":          it.Cleaned,
		"noise_stripped":   it.Noise,
		"query_candidates": it.Queries,
		"flags":            it.Flags,
		"parsed":           it.Parsed,
		"source_path":      it.sourcePath(),
	}
	if it.MediaPath != "" {
		out["wrapper"] = map[string]any{
			"outer_dir":  it.Path,
			"media_path": it.MediaPath,
			"media_id":   it.MediaID,
			"media_name": it.MediaName,
			"companions": it.Companions,
		}
	}
	return out
}

func hasFlag(flags []string, target string) bool {
	for _, f := range flags {
		if f == target {
			return true
		}
	}
	return false
}

func looksLikeWrapperDir(name string, isDir bool) bool {
	if !isDir {
		return false
	}
	_, ext := splitExt(name)
	return videoExts[ext]
}

type intakeParams struct {
	Staging     string `json:"staging"`
	ShowSkipped bool   `json:"show_skipped,omitempty"`
	MinSizeMB   int    `json:"min_size_mb,omitempty"`
	Descend     *bool  `json:"descend,omitempty"`
}

func (s *Service) mediaIntake(ctx context.Context, r Request) (any, error) {
	acc, err := s.activeAccount(ctx, r.Account)
	if err != nil {
		return nil, err
	}
	var p intakeParams
	if err := decodeParams(r.Params, &p); err != nil || strings.TrimSpace(p.Staging) == "" {
		return nil, errors.New("intake 需要提供中转目录路径")
	}
	descend := true
	if p.Descend != nil {
		descend = *p.Descend
	}
	resolved, err := s.resolvePath(ctx, acc, p.Staging, r.Refresh)
	if err != nil {
		return nil, err
	}
	rawItems, err := s.Files.List(ctx, acc.ID, resolved.ID, r.Refresh)
	if err != nil {
		return nil, err
	}
	threshold := int64(p.MinSizeMB) * 1024 * 1024
	var items []intakeItem
	for _, fi := range rawItems {
		if threshold > 0 && !fi.IsDir && fi.Size < threshold {
			continue
		}
		parsed := guessEpisode(fi.Name, fi.IsDir)
		cleaned, noise, _ := stripNoise(fi.Name, false)
		queries := queryCandidates(fi.Name)
		flags := classifyIntakeFlags(fi.Name, parsed, cleaned)
		if level, _ := titleConfidence(fi.Name, cleaned, queries); level == "low" {
			flags = append(flags, "title_uncertain")
		}
		it := intakeItem{
			Path:    joinPath(resolved.Path, fi.Name),
			ID:      fi.ID,
			Name:    fi.Name,
			IsDir:   fi.IsDir,
			Size:    fi.Size,
			Parsed:  parsed,
			Cleaned: cleaned,
			Noise:   noise,
			Queries: queries,
			Year:    parseYear(fi.Name),
			Flags:   flags,
		}
		if descend && looksLikeWrapperDir(fi.Name, fi.IsDir) {
			if children, cerr := s.Files.List(ctx, acc.ID, fi.ID, r.Refresh); cerr == nil {
				var vids []domain.FileItem
				for _, c := range children {
					if !c.IsDir {
						if _, ext := splitExt(c.Name); videoExts[ext] {
							vids = append(vids, c)
						}
					}
				}
				if len(vids) == 1 {
					v := vids[0]
					it.MediaPath = joinPath(it.Path, v.Name)
					it.MediaID = v.ID
					it.MediaName = v.Name
					for _, c := range children {
						if !c.IsDir && c.ID != v.ID {
							it.Companions = append(it.Companions, c.Name)
						}
					}
					it.Flags = append(it.Flags, "wrapper_dir")
				}
			}
		}
		items = append(items, it)
	}

	var searchable, skipped []intakeItem
	for _, it := range items {
		if hasFlag(it.Flags, "unlikely_tmdb") {
			skipped = append(skipped, it)
		} else {
			searchable = append(searchable, it)
		}
	}

	// Group searchable releases
	type relGroup struct {
		key   string
		items []intakeItem
	}
	groupsMap := map[string]*relGroup{}
	labels := map[string]string{}
	for _, it := range searchable {
		head := it.Name
		if len(it.Queries) > 0 {
			head = it.Queries[0]
		}
		key := reNormKey.ReplaceAllString(strings.ToLower(head), "")
		if key == "" {
			key = it.Name
		}
		if prev, ok := labels[key]; !ok || len(head) < len(prev) {
			labels[key] = head
		}
		g, ok := groupsMap[key]
		if !ok {
			g = &relGroup{key: key}
			groupsMap[key] = g
		}
		g.items = append(g.items, it)
	}
	groupsList := make([]*relGroup, 0, len(groupsMap))
	for k, g := range groupsMap {
		g.key = labels[k]
		groupsList = append(groupsList, g)
	}
	sort.Slice(groupsList, func(i, j int) bool {
		if len(groupsList[i].items) != len(groupsList[j].items) {
			return len(groupsList[i].items) > len(groupsList[j].items)
		}
		return groupsList[i].key < groupsList[j].key
	})

	groupsOut := make([]map[string]any, 0, len(groupsList))
	for _, g := range groupsList {
		byName := map[string]intakeItem{}
		guesses := make([]EpisodeGuess, 0, len(g.items))
		qSeen := map[string]bool{}
		var queries []string
		flagSet := map[string]bool{}
		epSet := map[int]bool{}
		yearSet := map[int]bool{}
		itemMaps := make([]map[string]any, 0, len(g.items))

		for _, it := range g.items {
			byName[it.Name] = it
			guesses = append(guesses, it.Parsed)
			itemMaps = append(itemMaps, it.toMap())
			for _, q := range it.Queries {
				if !qSeen[q] && len(queries) < 6 {
					qSeen[q] = true
					queries = append(queries, q)
				}
			}
			for _, f := range it.Flags {
				flagSet[f] = true
			}
			if it.Parsed.Episode != nil {
				epSet[*it.Parsed.Episode] = true
			}
			if it.Year != nil {
				yearSet[*it.Year] = true
			}
		}
		cGroups, orphans := companionGroups(guesses)
		pairs := make([]map[string]any, 0, len(cGroups))
		for _, cg := range cGroups {
			vit := byName[cg.video.Name]
			comps := make([]string, 0, len(cg.companions))
			for _, c := range cg.companions {
				if cit, ok := byName[c.Name]; ok {
					comps = append(comps, cit.sourcePath())
				}
			}
			pairs = append(pairs, map[string]any{
				"video":          vit.sourcePath(),
				"episode":        cg.video.Episode,
				"episode_source": cg.video.EpisodeSource,
				"companions":     comps,
			})
		}
		var unpaired []map[string]any
		for _, o := range orphans {
			if oit, ok := byName[o.Name]; ok {
				unpaired = append(unpaired, map[string]any{"path": oit.sourcePath(), "kind": o.Kind})
			}
		}
		flags := make([]string, 0, len(flagSet))
		for f := range flagSet {
			flags = append(flags, f)
		}
		sort.Strings(flags)

		gm := map[string]any{
			"group_key":        g.key,
			"item_count":       len(g.items),
			"query_candidates": queries,
			"flags":            flags,
			"pairs":            pairs,
			"items":            itemMaps,
		}
		if len(unpaired) > 0 {
			gm["unpaired"] = unpaired
		}
		if len(epSet) > 0 {
			eps := make([]int, 0, len(epSet))
			for e := range epSet {
				eps = append(eps, e)
			}
			sort.Ints(eps)
			gm["episodes_present"] = eps
			gm["episode_range"] = []int{eps[0], eps[len(eps)-1]}
			gm["episode_count"] = len(eps)
			var gaps []int
			for n := eps[0]; n <= eps[len(eps)-1]; n++ {
				if !epSet[n] {
					gaps = append(gaps, n)
				}
			}
			if len(gaps) > 0 {
				gm["episode_gaps"] = gaps
			}
		}
		if len(yearSet) > 0 {
			ys := make([]int, 0, len(yearSet))
			for y := range yearSet {
				ys = append(ys, y)
			}
			sort.Ints(ys)
			gm["years"] = ys
		}
		groupsOut = append(groupsOut, gm)
	}

	out := map[string]any{
		"staging":       resolved.Path,
		"total":         len(items),
		"needs_tmdb":    len(searchable),
		"unlikely_tmdb": len(skipped),
		"groups":        groupsOut,
	}
	if p.ShowSkipped {
		skOut := make([]map[string]any, 0, len(skipped))
		for _, sk := range skipped {
			skOut = append(skOut, map[string]any{"path": sk.Path, "name": sk.Name, "flags": sk.Flags})
		}
		out["skipped"] = skOut
	}
	return out, nil
}

type explainParams struct {
	Target string `json:"target"`
	AsName bool   `json:"as_name,omitempty"`
}

func explainName(name, filePath string) map[string]any {
	cleaned, removed, trace := stripNoise(name, true)
	queries := queryCandidates(name)
	parsed := guessEpisode(name)
	level, reasons := titleConfidence(name, cleaned, queries)
	stem, _ := splitExt(name)

	qSet := map[string]bool{}
	for _, q := range queries {
		qSet[q] = true
	}
	var fallbacks []string
	fbSeen := map[string]bool{}
	addFB := func(v string) {
		v = strings.TrimSpace(reMultiSpace.ReplaceAllString(v, " "))
		if len([]rune(v)) >= 2 && !qSet[v] && !fbSeen[v] {
			fbSeen[v] = true
			fallbacks = append(fallbacks, v)
		}
	}
	addFB(stem)
	addFB(reStripNonCJK.ReplaceAllString(stem, " "))
	addFB(strings.Join(reLatinRun.FindAllString(stem, -1), " "))

	return map[string]any{
		"original_name":      name,
		"path":               filePath,
		"cleaned":            cleaned,
		"query_candidates":   queries,
		"raw_fallbacks":      fallbacks,
		"confidence":         level,
		"confidence_reasons": reasons,
		"noise_stripped":     removed,
		"trace":              trace,
		"parsed":             parsed,
		"flags":              classifyIntakeFlags(name, parsed, cleaned),
		"hint":               "清洗是有损的。若候选词都搜不到，改用 raw_fallbacks 里的原名去搜，或对照 trace 找出关键词是在哪一步被剥掉的。",
	}
}

func (s *Service) mediaExplain(ctx context.Context, r Request) (any, error) {
	var p explainParams
	if err := decodeParams(r.Params, &p); err != nil || strings.TrimSpace(p.Target) == "" {
		return nil, errors.New("explain 需要提供路径或文件名")
	}
	name, filePath := p.Target, ""
	if !p.AsName && s.Files != nil && s.Store != nil {
		if acc, err := s.activeAccount(ctx, r.Account); err == nil {
			if res, rerr := s.resolvePath(ctx, acc, p.Target, false); rerr == nil && res != nil {
				filePath = res.Path
				_, name = splitParent(res.Path)
			}
		}
	}
	return explainName(name, filePath), nil
}
