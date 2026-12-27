package builtin

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"litepan/internal/domain"
	"litepan/internal/offlinedownload"
)

const (
	subKVPrefix    = "sub:"
	subTransitRoot = "/云下载"
)

type AnimeSubscription struct {
	ID               string   `json:"id"`
	Title            string   `json:"title"`
	TMDBID           int      `json:"tmdb_id"`
	MediaType        string   `json:"media_type"`
	Year             *int     `json:"year,omitempty"`
	TargetDir        string   `json:"target_dir"`
	SubgroupName     string   `json:"subgroup_name,omitempty"`
	RSSURL           string   `json:"rss_url,omitempty"`
	FilterKeyword    string   `json:"filter_keyword,omitempty"`
	Season           *int     `json:"season,omitempty"`
	EpisodeOffset    int      `json:"episode_offset"`
	LastDownloadedEp int      `json:"last_downloaded_ep"`
	DownloadedHashes []string `json:"downloaded_hashes"`
}

type RssEpisodeItem struct {
	Title      string `json:"title"`
	Magnet     string `json:"magnet"`
	InfoHash   string `json:"info_hash"`
	PubDate    string `json:"pub_date"`
	Size       string `json:"size"`
	TorrentURL string `json:"torrent_url,omitempty"`
}

var reHex40 = regexp.MustCompile(`[a-fA-F0-9]{40}`)

func parseMikanRSS(xmlContent, filterKeyword string) ([]RssEpisodeItem, error) {
	var doc struct {
		Channel struct {
			Items []struct {
				Title     string `xml:"title"`
				Link      string `xml:"link"`
				GUID      string `xml:"guid"`
				PubDate   string `xml:"pubDate"`
				Enclosure struct {
					URL    string `xml:"url,attr"`
					Length int64  `xml:"length,attr"`
				} `xml:"enclosure"`
			} `xml:"item"`
		} `xml:"channel"`
	}
	if err := xml.Unmarshal([]byte(xmlContent), &doc); err != nil {
		return nil, fmt.Errorf("解析 RSS XML 失败：%w", err)
	}
	kw := strings.ToLower(strings.TrimSpace(filterKeyword))
	out := make([]RssEpisodeItem, 0, len(doc.Channel.Items))
	for _, node := range doc.Channel.Items {
		title := strings.TrimSpace(node.Title)
		if kw != "" && !strings.Contains(strings.ToLower(title), kw) {
			continue
		}
		var magnet, torrentURL string
		if strings.HasPrefix(node.Enclosure.URL, "magnet:") {
			magnet = node.Enclosure.URL
		} else if node.Enclosure.URL != "" {
			torrentURL = node.Enclosure.URL
		}
		link := strings.TrimSpace(node.Link)
		if strings.HasPrefix(link, "magnet:") {
			magnet = link
		} else if link != "" && torrentURL == "" {
			torrentURL = link
		}
		if magnet == "" && strings.HasPrefix(strings.TrimSpace(node.GUID), "magnet:") {
			magnet = strings.TrimSpace(node.GUID)
		}
		ih := extractInfoHash(magnet)
		if ih == "" && torrentURL != "" {
			if m := reHex40.FindString(torrentURL); m != "" {
				ih = strings.ToLower(m)
				if magnet == "" {
					magnet = fmt.Sprintf("magnet:?xt=urn:btih:%s&dn=%s", ih, url.QueryEscape(title))
				}
			}
		}
		if ih == "" {
			continue
		}
		size := ""
		if node.Enclosure.Length > 0 {
			size = fmt.Sprintf("%.1f MB", float64(node.Enclosure.Length)/(1024*1024))
		}
		out = append(out, RssEpisodeItem{
			Title:      title,
			Magnet:     magnet,
			InfoHash:   ih,
			PubDate:    strings.TrimSpace(node.PubDate),
			Size:       size,
			TorrentURL: torrentURL,
		})
	}
	return out, nil
}

func (s *Service) fetchSubNewEpisodes(ctx context.Context, sub AnimeSubscription, proxyURL string) ([]RssEpisodeItem, error) {
	if strings.TrimSpace(sub.RSSURL) == "" {
		return nil, nil
	}
	tr := s.sourceTransport
	if tr == nil && strings.TrimSpace(proxyURL) != "" {
		if parsed, err := url.Parse(strings.TrimSpace(proxyURL)); err == nil {
			tr = &http.Transport{Proxy: http.ProxyURL(parsed)}
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sub.RSSURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "litepan-cli")
	hc := http.Client{Timeout: 20 * time.Second, Transport: tr}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("RSS 返回 HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	all, err := parseMikanRSS(string(body), sub.FilterKeyword)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, h := range sub.DownloadedHashes {
		seen[strings.ToLower(h)] = true
	}
	var fresh []RssEpisodeItem
	for _, it := range all {
		if !seen[strings.ToLower(it.InfoHash)] {
			fresh = append(fresh, it)
		}
	}
	return fresh, nil
}

// ---------- Subscription CRUD in cli_kv ----------

func (s *Service) loadSubscriptions(ctx context.Context) ([]AnimeSubscription, error) {
	if s.CLIState == nil {
		return nil, errors.New("CLI 状态存储未就绪")
	}
	entries, err := s.CLIState.ListKVPrefix(ctx, subKVPrefix)
	if err != nil {
		return nil, err
	}
	out := make([]AnimeSubscription, 0, len(entries))
	for _, e := range entries {
		var sub AnimeSubscription
		if json.Unmarshal([]byte(e.Value), &sub) == nil && sub.ID != "" {
			if sub.DownloadedHashes == nil {
				sub.DownloadedHashes = []string{}
			}
			out = append(out, sub)
		}
	}
	return out, nil
}

func (s *Service) getSubscription(ctx context.Context, id string) (*AnimeSubscription, error) {
	if s.CLIState == nil {
		return nil, errors.New("CLI 状态存储未就绪")
	}
	raw, ok, err := s.CLIState.GetKV(ctx, subKVPrefix+id)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	var sub AnimeSubscription
	if err := json.Unmarshal([]byte(raw), &sub); err != nil {
		return nil, err
	}
	if sub.DownloadedHashes == nil {
		sub.DownloadedHashes = []string{}
	}
	return &sub, nil
}

func (s *Service) saveSubscription(ctx context.Context, sub AnimeSubscription) error {
	if s.CLIState == nil {
		return errors.New("CLI 状态存储未就绪")
	}
	if sub.DownloadedHashes == nil {
		sub.DownloadedHashes = []string{}
	}
	b, _ := json.Marshal(sub)
	return s.CLIState.SetKV(ctx, subKVPrefix+sub.ID, string(b))
}

func (s *Service) recordSubDownloaded(ctx context.Context, sub *AnimeSubscription, infoHash string, ep *int) error {
	low := strings.ToLower(strings.TrimSpace(infoHash))
	if low != "" {
		found := false
		for _, h := range sub.DownloadedHashes {
			if strings.ToLower(h) == low {
				found = true
				break
			}
		}
		if !found {
			sub.DownloadedHashes = append(sub.DownloadedHashes, low)
		}
	}
	if ep != nil && *ep > sub.LastDownloadedEp {
		sub.LastDownloadedEp = *ep
	}
	return s.saveSubscription(ctx, *sub)
}

// ---------- Subscription RPC handlers ----------

func (s *Service) subList(ctx context.Context, _ Request) (any, error) {
	subs, err := s.loadSubscriptions(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{"count": len(subs), "subscriptions": subs}, nil
}

type subAddParams struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	TMDBID        int    `json:"tmdb_id"`
	RSSURL        string `json:"rss_url"`
	SubgroupName  string `json:"subgroup_name,omitempty"`
	TargetDir     string `json:"target_dir,omitempty"`
	FilterKeyword string `json:"filter_keyword,omitempty"`
	Season        *int   `json:"season,omitempty"`
	EpisodeOffset *int   `json:"episode_offset,omitempty"`
	Year          *int   `json:"year,omitempty"`
	MediaType     string `json:"media_type,omitempty"`
}

func (s *Service) subAdd(ctx context.Context, r Request) (any, error) {
	var p subAddParams
	if err := decodeParams(r.Params, &p); err != nil || p.ID == "" || p.Title == "" || p.TMDBID <= 0 || p.RSSURL == "" {
		return nil, errors.New("sub add 需要 ID、--title、--tmdb 与 --rss")
	}
	existing, _ := s.getSubscription(ctx, p.ID)
	sub := AnimeSubscription{
		ID:               p.ID,
		Title:            p.Title,
		TMDBID:           p.TMDBID,
		MediaType:        firstNonEmpty(p.MediaType, "tv"),
		Year:             p.Year,
		TargetDir:        firstNonEmpty(p.TargetDir, "/新番"),
		SubgroupName:     p.SubgroupName,
		RSSURL:           p.RSSURL,
		FilterKeyword:    p.FilterKeyword,
		Season:           p.Season,
		DownloadedHashes: []string{},
	}
	if existing != nil {
		sub.DownloadedHashes = existing.DownloadedHashes
		sub.LastDownloadedEp = existing.LastDownloadedEp
		if sub.Season == nil {
			sub.Season = existing.Season
		}
		if p.EpisodeOffset == nil {
			sub.EpisodeOffset = existing.EpisodeOffset
		}
	}
	if p.EpisodeOffset != nil {
		sub.EpisodeOffset = *p.EpisodeOffset
	}
	if err := s.saveSubscription(ctx, sub); err != nil {
		return nil, err
	}
	return sub, nil
}

type subIDParams struct {
	ID    string `json:"id,omitempty"`
	Proxy string `json:"proxy,omitempty"`
}

func (s *Service) subRemove(ctx context.Context, r Request) (any, error) {
	if s.CLIState == nil {
		return nil, errors.New("CLI 状态存储未就绪")
	}
	var p subIDParams
	if err := decodeParams(r.Params, &p); err != nil || p.ID == "" {
		return nil, errors.New("请提供要删除的订阅 ID")
	}
	existing, _ := s.getSubscription(ctx, p.ID)
	if existing == nil {
		return nil, fmt.Errorf("未找到订阅 %s", p.ID)
	}
	if err := s.CLIState.DeleteKV(ctx, subKVPrefix+p.ID); err != nil {
		return nil, err
	}
	return map[string]any{"success": true, "id": p.ID}, nil
}

func (s *Service) subCheck(ctx context.Context, r Request) (any, error) {
	var p subIDParams
	_ = decodeParams(r.Params, &p)
	subs, err := s.selectSubscriptions(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	results := make([]map[string]any, 0, len(subs))
	for _, sub := range subs {
		fresh, ferr := s.fetchSubNewEpisodes(ctx, sub, p.Proxy)
		if ferr != nil {
			results = append(results, map[string]any{
				"subscription": sub,
				"error":        ferr.Error(),
				"has_update":   false,
				"new_count":    0,
				"new_items":    []RssEpisodeItem{},
			})
			continue
		}
		results = append(results, map[string]any{
			"subscription": sub,
			"has_update":   len(fresh) > 0,
			"new_count":    len(fresh),
			"new_items":    fresh,
		})
	}
	return map[string]any{"count": len(results), "results": results}, nil
}

type subRecordParams struct {
	ID       string `json:"id"`
	InfoHash string `json:"info_hash"`
	Episode  *int   `json:"episode,omitempty"`
}

func (s *Service) subRecord(ctx context.Context, r Request) (any, error) {
	var p subRecordParams
	if err := decodeParams(r.Params, &p); err != nil || p.ID == "" || p.InfoHash == "" {
		return nil, errors.New("sub record 需要订阅 ID 与 --hash")
	}
	sub, err := s.getSubscription(ctx, p.ID)
	if err != nil || sub == nil {
		return nil, fmt.Errorf("未找到订阅 %s", p.ID)
	}
	if err := s.recordSubDownloaded(ctx, sub, p.InfoHash, p.Episode); err != nil {
		return nil, err
	}
	return sub, nil
}

type subRunParams struct {
	ID      string `json:"id,omitempty"`
	Publish bool   `json:"publish,omitempty"`
	Detach  bool   `json:"detach,omitempty"`
	Timeout int    `json:"timeout,omitempty"`
	Proxy   string `json:"proxy,omitempty"`
}

func computeSubtitleNewName(videoOld, videoNew, subOld string) string {
	vStem, _ := splitExt(videoOld)
	vNewStem, _ := splitExt(videoNew)
	sStem, sExt := splitExt(subOld)
	diff := ""
	if strings.HasPrefix(sStem, vStem) {
		diff = sStem[len(vStem):]
	} else if sStem != vStem {
		diff = "." + sStem
	}
	return vNewStem + diff + sExt
}

func (s *Service) determineSubTargetPaths(ctx context.Context, acc *domain.Account, sub AnimeSubscription, ep int, ext string) (string, string, string, error) {
	existingShow := ""
	if res, err := s.tryResolve(ctx, acc, sub.TargetDir, false); err == nil && res != nil {
		if !res.IsDir {
			return "", "", "", fmt.Errorf("目标路径 %s 不是目录", sub.TargetDir)
		}
		children, lerr := s.Files.List(ctx, acc.ID, res.ID, false)
		if lerr != nil {
			return "", "", "", lerr
		}
		for _, c := range children {
			if c.IsDir {
				if tid := parseTMDBID(c.Name); tid != nil && *tid == sub.TMDBID {
					existingShow = c.Name
					break
				}
			}
		}
	}
	tid := sub.TMDBID
	showName := existingShow
	if showName == "" {
		showName = formatShowDir(sub.Title, sub.Year, &tid)
	}
	info := parseShowDir(showName)
	showPath := joinPath(sub.TargetDir, showName)
	seasonPath := joinPath(showPath, formatSeasonDir(*sub.Season))
	targetName := formatEpisode(info.Title, *sub.Season, ep, ext, info.Year, "")
	return showPath, seasonPath, targetName, nil
}

func (s *Service) subRun(ctx context.Context, r Request) (any, error) {
	acc, err := s.activeAccount(ctx, r.Account)
	if err != nil {
		return nil, err
	}
	var p subRunParams
	_ = decodeParams(r.Params, &p)
	if p.Timeout <= 0 {
		p.Timeout = 1800
	}
	subs, err := s.selectSubscriptions(ctx, p.ID)
	if err != nil {
		return nil, err
	}

	results := make([]map[string]any, 0, len(subs))
	var landed []publishMove
	hasFailed := false

	for i := range subs {
		sub := subs[i]
		subRes := map[string]any{"id": sub.ID, "title": sub.Title, "items": []map[string]any{}}
		fresh, ferr := s.fetchSubNewEpisodes(ctx, sub, p.Proxy)
		if ferr != nil {
			subRes["error"] = ferr.Error()
			results = append(results, subRes)
			hasFailed = true
			continue
		}
		sort.Slice(fresh, func(a, b int) bool { return fresh[a].PubDate < fresh[b].PubDate })
		itemsOut := make([]map[string]any, 0, len(fresh))

		for _, item := range fresh {
			if sub.Season == nil {
				itemsOut = append(itemsOut, map[string]any{
					"title": item.Title, "info_hash": item.InfoHash, "status": "needs_review",
					"reason": fmt.Sprintf("订阅未设定季，先用 litepan sub add %s ... --season N 设定", sub.ID),
				})
				continue
			}
			g := guessEpisode(item.Title)
			if g.Episode == nil {
				itemsOut = append(itemsOut, map[string]any{
					"title": item.Title, "info_hash": item.InfoHash, "status": "needs_review", "reason": "集号解析不出",
				})
				continue
			}
			rawEp := *g.Episode
			tmdbEp := rawEp - sub.EpisodeOffset
			if tmdbEp < 1 {
				itemsOut = append(itemsOut, map[string]any{
					"title": item.Title, "info_hash": item.InfoHash, "episode": rawEp, "tmdb_episode": tmdbEp,
					"status": "needs_review", "reason": fmt.Sprintf("offset 后集号小于 1 (%d - %d = %d)", rawEp, sub.EpisodeOffset, tmdbEp),
				})
				continue
			}
			_, seasonDir, targetName, perr := s.determineSubTargetPaths(ctx, acc, sub, tmdbEp, ".mkv")
			if perr != nil {
				hasFailed = true
				itemsOut = append(itemsOut, map[string]any{
					"title": item.Title, "info_hash": item.InfoHash, "episode": rawEp, "status": "failed", "error": perr.Error(),
				})
				continue
			}
			if !r.Commit {
				itemsOut = append(itemsOut, map[string]any{
					"title": item.Title, "info_hash": item.InfoHash, "episode": rawEp, "tmdb_episode": tmdbEp,
					"target_dir": seasonDir, "target_name": targetName, "status": "planned",
				})
				continue
			}

			// Commit path: offline download -> wait -> unwrap -> relocate -> journal -> record
			if s.OfflineDownloads == nil {
				hasFailed = true
				itemsOut = append(itemsOut, map[string]any{"title": item.Title, "status": "failed", "error": "离线下载服务未就绪"})
				continue
			}
			transitDest := joinPath(subTransitRoot, sub.Title)
			transitNode, _, derr := s.ensureDir(ctx, acc, transitDest)
			if derr != nil {
				hasFailed = true
				itemsOut = append(itemsOut, map[string]any{"title": item.Title, "status": "failed", "error": derr.Error()})
				continue
			}
			magnet := firstNonEmpty(item.Magnet, "magnet:?xt=urn:btih:"+item.InfoHash)
			created, aerr := s.OfflineDownloads.AddURLs(ctx, offlinedownload.AddURLParams{
				AccountID:         acc.ID,
				URLs:              []string{magnet},
				TargetParentID:    transitNode.ID,
				TargetDisplayPath: transitNode.Path,
			})
			if aerr != nil || len(created) == 0 {
				hasFailed = true
				errText := "未能创建离线任务"
				if aerr != nil {
					errText = aerr.Error()
				}
				itemsOut = append(itemsOut, map[string]any{"title": item.Title, "status": "failed", "error": errText})
				continue
			}
			taskID := created[0].TaskID
			latest, ok := s.waitOfflineSingle(ctx, acc.ID, taskID, time.Duration(p.Timeout)*time.Second)
			if !ok {
				hasFailed = true
				itemsOut = append(itemsOut, map[string]any{"title": item.Title, "status": "failed", "error": firstNonEmpty(latest.Error, latest.Message, "离线下载失败或超时")})
				continue
			}
			transitItems, _ := s.Files.List(ctx, acc.ID, transitNode.ID, true)
			var found *domain.FileItem
			for j := range transitItems {
				if (latest.FileID != "" && transitItems[j].ID == latest.FileID) || (latest.Name != "" && transitItems[j].Name == latest.Name) {
					cp := transitItems[j]
					found = &cp
					break
				}
			}
			if found == nil {
				itemsOut = append(itemsOut, map[string]any{"title": item.Title, "status": "needs_review", "reason": "中转目录未找到下载产物"})
				continue
			}
			folderPath := transitDest
			children := []domain.FileItem{*found}
			if found.IsDir {
				folderPath = joinPath(transitDest, found.Name)
				children, _ = s.Files.List(ctx, acc.ID, found.ID, true)
			}
			guesses := make([]EpisodeGuess, 0, len(children))
			var videos []EpisodeGuess
			for _, c := range children {
				cg := guessEpisode(c.Name, c.IsDir)
				guesses = append(guesses, cg)
				if cg.Kind == "video" {
					videos = append(videos, cg)
				}
			}
			if len(videos) != 1 {
				itemsOut = append(itemsOut, map[string]any{
					"title": item.Title, "status": "needs_review",
					"reason": fmt.Sprintf("目录中含有 %d 个视频文件（需要恰好 1 个）", len(videos)),
				})
				continue
			}
			vid := videos[0]
			ext := firstNonEmpty(vid.Ext, ".mkv")
			_, seasonDir, targetName, perr = s.determineSubTargetPaths(ctx, acc, sub, tmdbEp, ext)
			if perr != nil {
				hasFailed = true
				itemsOut = append(itemsOut, map[string]any{"title": item.Title, "status": "failed", "error": perr.Error()})
				continue
			}
			cGroups, orphans := companionGroups(guesses)
			actions := []Action{
				{ID: "a_mkdir", Op: "mkdir", Path: seasonDir},
				{ID: "a_video", Op: "relocate", SrcPath: joinPath(folderPath, vid.Name), DstDir: seasonDir, To: targetName, DependsOn: []string{"a_mkdir"}},
			}
			for _, cg := range cGroups {
				if cg.video.Name == vid.Name {
					for idx, cs := range cg.companions {
						actions = append(actions, Action{
							ID:        fmt.Sprintf("a_sub_%d", idx),
							Op:        "relocate",
							SrcPath:   joinPath(folderPath, cs.Name),
							DstDir:    seasonDir,
							To:        computeSubtitleNewName(vid.Name, targetName, cs.Name),
							DependsOn: []string{"a_mkdir"},
						})
					}
				}
			}
			rep, _, jid, eerr := s.executePlan(ctx, acc, Plan{Version: 1, Actions: actions}, PlanOptions{
				Commit: true, Verify: true, Title: fmt.Sprintf("sub %s E%02d", sub.ID, rawEp),
			})
			if eerr != nil || !rep.OK() {
				hasFailed = true
				errMsg := "执行归位计划失败"
				if eerr != nil {
					errMsg = eerr.Error()
				}
				itemsOut = append(itemsOut, map[string]any{"title": item.Title, "status": "failed", "error": errMsg, "journal_id": jid})
				continue
			}
			_ = s.recordSubDownloaded(ctx, &sub, item.InfoHash, &rawEp)
			landed = append(landed, publishMove{Src: joinPath(folderPath, vid.Name), Dst: joinPath(seasonDir, targetName)})
			row := map[string]any{
				"title": item.Title, "info_hash": item.InfoHash, "episode": rawEp, "tmdb_episode": tmdbEp,
				"target_dir": seasonDir, "target_name": targetName, "status": "done", "journal_id": jid,
			}
			if len(orphans) > 0 {
				var names []string
				for _, o := range orphans {
					names = append(names, o.Name)
				}
				row["orphans"] = names
			}
			itemsOut = append(itemsOut, row)
		}
		subRes["items"] = itemsOut
		results = append(results, subRes)
	}

	out := map[string]any{"commit": r.Commit, "failed": hasFailed, "results": results}
	if p.Publish {
		if !r.Commit {
			out["publish"] = map[string]any{"skipped": true, "reason": "预演模式不触发 publish，需加 --commit"}
		} else if len(landed) == 0 {
			out["publish"] = map[string]any{"skipped": true, "reason": "没有成功归位的剧集，跳过 publish"}
		} else {
			pubRes, perr := s.taskPublish(ctx, Request{
				Command: "task publish",
				Account: acc.ID,
				Params:  mustMarshal(publishParams{Moves: landed, Detach: p.Detach}),
			})
			if perr != nil {
				hasFailed = true
				out["failed"] = true
				out["publish"] = map[string]any{"failed": 1, "error": perr.Error()}
			} else {
				out["publish"] = pubRes
			}
		}
	}
	return out, nil
}

func (s *Service) selectSubscriptions(ctx context.Context, id string) ([]AnimeSubscription, error) {
	if strings.TrimSpace(id) != "" {
		sub, err := s.getSubscription(ctx, id)
		if err != nil {
			return nil, err
		}
		if sub == nil {
			return nil, fmt.Errorf("未找到订阅 %s", id)
		}
		return []AnimeSubscription{*sub}, nil
	}
	return s.loadSubscriptions(ctx)
}

func (s *Service) waitOfflineSingle(ctx context.Context, accountID int64, taskID string, timeout time.Duration) (offlinedownload.Task, bool) {
	deadline := time.Now().Add(timeout)
	var latest offlinedownload.Task
	for time.Now().Before(deadline) {
		_ = s.OfflineDownloads.Refresh(ctx, accountID, false)
		tasks, err := s.OfflineDownloads.List(ctx, accountID, false)
		if err == nil {
			for _, t := range tasks {
				if t.TaskID == taskID {
					latest = t
					if t.Status == "success" {
						return latest, true
					}
					if t.Status != "pending" && t.Status != "running" {
						return latest, false
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			return latest, false
		case <-time.After(5 * time.Second):
		}
	}
	return latest, false
}
