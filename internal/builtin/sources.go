package builtin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/unicode/norm"
)

const (
	defaultFetcherBase = "https://fetcher.server.aronnax.site"
	sourceCfgPrefix    = "source_config:"
	sourcePluginPrefix = "source_plugin:"
)

var (
	validSourceCategories = map[string]bool{"anime": true, "movie": true, "tv": true, "adult": true}
	validAnimeSources     = map[string]bool{"anime_garden": true, "nyaa": true, "sukebei": true}
	validAnimeSortBy      = map[string]bool{"relevance": true, "quality": true, "date": true, "seeders": true}
	validAnimeFormats     = map[string]bool{"legacy": true, "structured": true}
	validAnimeFilters     = map[string]bool{
		"titleKey": true, "fansub": true, "language": true, "subtitles": true,
		"resolution": true, "source": true, "videoCodec": true, "audio": true, "uploader": true,
	}
	animeFilterAliases = map[string]string{"video_codec": "videoCodec", "title_key": "titleKey"}
)

// ---------- Title facts (port of sources/titles.py) ----------

var (
	reSize         = regexp.MustCompile(`(?i)([\d.]+)\s*([KMGT]?)i?B`)
	reEpRange      = regexp.MustCompile(`(?:^|[^A-Za-z0-9-])(\d{1,3})[-~～](\d{1,3})`)
	reBatchWords   = regexp.MustCompile(`(?i)全\s*\d*\s*[集话話]|合集|全集|\bBD-?BOX\b|\bComplete\b|\bBatch\b|\bFin\b`)
	reLeadBracket  = regexp.MustCompile(`^\s*[\[【(（]([^\]】)）]{1,60})[\]】)）]`)
	reNotAGroup    = regexp.MustCompile(`(?i)^[\d\s.\-_/:：]+$|^(?:\d{3,4}p|4k|bd|bdrip|web(?:-?dl|-?rip)?|hevc|x26[45]|av1|mkv|mp4)$`)
	reDub          = regexp.MustCompile(`(?i)(?:^|[^a-z])dub(?:bed)?(?:$|[^a-z])|配音|中配|国语|國語|粤语|粵語`)
	reSubSimp      = regexp.MustCompile(`简|簡|(?:^|[^A-Za-z0-9])(?:CHS|GB|SC|chs|sc)(?:$|[^A-Za-z0-9])`)
	reSubTrad      = regexp.MustCompile(`繁|(?:^|[^A-Za-z0-9])(?:CHT|BIG5|TC|cht|tc|big5)(?:$|[^A-Za-z0-9])`)
	reSubBilingual = regexp.MustCompile(`双语|雙語|中日|日中|中英|英中`)
	reSubEmbedded  = regexp.MustCompile(`内封|內封|内嵌|內嵌|外挂|外掛`)
	reSubCNWords   = regexp.MustCompile(`中文|中字|汉化|漢化`)
	reSubCNGroup   = regexp.MustCompile(`字幕[组組社]|[汉漢]化[组組]|翻[译譯][组組]`)
	reSubEvidence  = regexp.MustCompile(`(?i)字幕|内嵌|內嵌|内封|內封|外挂|外掛|简|繁|簡|sub|chs|cht|big5`)
	reMetaSubTok   = regexp.MustCompile(`(?:^|[^a-z])(chs|cht|zh-hans|zh-hant|zh)(?:$|[^a-z])`)
	reForeignSubs  = regexp.MustCompile(`(?i)vostfr|multi[\s._-]*subs?|multisub|eng(?:lish)?[\s._-]*subs?|engsub|英文[内內]?[封嵌挂掛]?字幕|(?:ita|fre|ger|spa|por|rus)[a-z]*[\s._-]*subs?|sub[\s._-]*ita`)
	reResTitle     = regexp.MustCompile(`(?i)(?:^|[^0-9])(2160p|1080p|720p|480p|4k)(?:$|[^a-z0-9])`)
	reSourceTitle  = regexp.MustCompile(`(?i)\b(?:bd[\s._-]?remux|remux|bdrip|bd[\s._-]?rip|blu[\s._-]?ray|bdmv|bd|web[\s._-]?(?:dl|rip)|web|dvd|hdtv)\b`)
	reCodecAV1     = regexp.MustCompile(`(?i)av1`)
	reCodecH265    = regexp.MustCompile(`(?i)hevc|x\.?265|h\.?265`)
	reCodecH264    = regexp.MustCompile(`(?i)avc|x\.?264|h\.?264`)
	otherLangPre   = []string{"英文", "英語", "英语", "日文", "日語", "日语", "韩文", "韩语", "韓文", "韓語", "法文", "法语", "俄语", "英字", "日字", "英", "日"}
)

func parseHumanSize(text string) *int64 {
	m := reSize.FindStringSubmatch(text)
	if len(m) < 3 {
		return nil
	}
	v, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return nil
	}
	var mult float64 = 1
	switch strings.ToUpper(m[2]) {
	case "K":
		mult = 1024
	case "M":
		mult = 1024 * 1024
	case "G":
		mult = 1024 * 1024 * 1024
	case "T":
		mult = 1024 * 1024 * 1024 * 1024
	}
	n := int64(v * mult)
	return &n
}

func isSeasonPackTitle(title string) bool {
	if reBatchWords.MatchString(title) {
		return true
	}
	for _, m := range reEpRange.FindAllStringSubmatch(title, -1) {
		if len(m) >= 3 {
			a, _ := strconv.Atoi(m[1])
			b, _ := strconv.Atoi(m[2])
			if b > a {
				return true
			}
		}
	}
	return false
}

func releaseGroupTitle(title string) string {
	rest := strings.Map(func(r rune) rune {
		if r == '\u200b' || r == '\u200c' || r == '\u200d' || r == '\u2060' || r == '\ufeff' {
			return -1
		}
		return r
	}, title)
	for i := 0; i < 4; i++ {
		m := reLeadBracket.FindStringSubmatchIndex(rest)
		if m == nil {
			return ""
		}
		cand := strings.Join(strings.Fields(rest[m[2]:m[3]]), " ")
		if cand != "" && !reNotAGroup.MatchString(cand) {
			return cand
		}
		rest = rest[m[1]:]
	}
	return ""
}

func chineseEmbedded(title string) bool {
	for _, loc := range reSubEmbedded.FindAllStringIndex(title, -1) {
		start := loc[0]
		prefix := title[:start]
		isOther := false
		for _, ol := range otherLangPre {
			if strings.HasSuffix(prefix, ol) {
				isOther = true
				break
			}
		}
		if !isOther {
			return true
		}
	}
	return false
}

func subtitleKind(title string, meta map[string]any) string {
	if reDub.MatchString(title) && !reSubEvidence.MatchString(title) {
		return "无中文字幕"
	}
	metaStr := strings.ToLower(asStr(meta["language"]) + " " + asStr(meta["subtitles"]))
	found := map[string]bool{}
	for _, m := range reMetaSubTok.FindAllStringSubmatch(metaStr, -1) {
		if len(m) > 1 {
			found[m[1]] = true
		}
	}
	simp := reSubSimp.MatchString(title) || found["chs"] || found["zh-hans"]
	trad := reSubTrad.MatchString(title) || found["cht"] || found["zh-hant"]
	switch {
	case simp && trad:
		return "简繁"
	case simp:
		return "简体"
	case trad:
		return "繁体"
	case reSubBilingual.MatchString(title):
		return "双语"
	case found["zh"] || reSubCNWords.MatchString(title) || chineseEmbedded(title) || reSubCNGroup.MatchString(releaseGroupTitle(title)):
		return "中文字幕"
	}
	if reDub.MatchString(title) || reForeignSubs.MatchString(title) || strings.Contains(strings.ToLower(asStr(meta["subtitles"])), "multi-subs") {
		return "无中文字幕"
	}
	return ""
}

func releaseResolution(title string, meta map[string]any) string {
	if r := strings.ToLower(asStr(meta["resolution"])); r != "" && r != "unknown" {
		return r
	}
	if m := reResTitle.FindStringSubmatch(title); len(m) > 1 {
		return strings.ToLower(m[1])
	}
	return ""
}

func releaseSource(title string, meta map[string]any) string {
	raw := strings.TrimSpace(strings.ToLower(asStr(meta["source"])))
	if raw == "" || raw == "unknown" {
		raw = strings.TrimSpace(strings.ToLower(reSourceTitle.FindString(title)))
	}
	switch {
	case strings.HasPrefix(raw, "bd") || strings.Contains(raw, "blu") || strings.Contains(raw, "remux"):
		return "BD"
	case strings.HasPrefix(raw, "web"):
		return "WEB"
	case strings.HasPrefix(raw, "dvd"):
		return "DVD"
	case strings.Contains(raw, "tv"):
		return "TV"
	default:
		return ""
	}
}

func releaseVideoCodec(title string, meta map[string]any) string {
	if raw := strings.ToLower(asStr(meta["video_codec"])); raw != "" && raw != "unknown" {
		return raw
	}
	text := norm.NFKC.String(title)
	switch {
	case reCodecAV1.MatchString(text):
		return "av1"
	case reCodecH265.MatchString(text):
		return "h265"
	case reCodecH264.MatchString(text):
		return "h264"
	default:
		return ""
	}
}

// ---------- Normalized Release & Deduplication ----------

type Release struct {
	Provider     string         `json:"provider"`
	SubSource    string         `json:"sub_source"`
	Title        string         `json:"title"`
	Magnet       string         `json:"magnet"`
	URL          string         `json:"url"`
	InfoHash     string         `json:"info_hash"`
	SizeBytes    *int64         `json:"size_bytes"`
	Size         string         `json:"size"`
	Seeders      *int           `json:"seeders"`
	Leechers     *int           `json:"leechers"`
	PublishedAt  string         `json:"published_at"`
	IsSeasonPack bool           `json:"is_season_pack"`
	Group        string         `json:"group"`
	Resolution   string         `json:"resolution"`
	Source       string         `json:"source"`
	Subtitles    string         `json:"subtitles"`
	VideoCodec   string         `json:"video_codec"`
	Raw          map[string]any `json:"raw,omitempty"`
}

func (r Release) mergeKey() string {
	if r.InfoHash != "" {
		return r.InfoHash
	}
	if r.Magnet != "" {
		return r.Magnet
	}
	if r.URL != "" {
		return r.URL
	}
	return r.Provider + ":" + r.Title
}

func hasChineseSubLabel(s string) bool {
	return s == "简体" || s == "繁体" || s == "简繁" || s == "双语" || s == "中文字幕"
}

func mergeReleases(batches [][]Release) []Release {
	kept := map[string]Release{}
	order := []string{}
	for _, batch := range batches {
		for _, rel := range batch {
			k := rel.mergeKey()
			cur, exists := kept[k]
			if !exists {
				kept[k] = rel
				order = append(order, k)
				continue
			}
			winner, other := cur, rel
			if hasChineseSubLabel(rel.Subtitles) && !hasChineseSubLabel(cur.Subtitles) {
				winner, other = rel, cur
			}
			if other.Seeders != nil && (winner.Seeders == nil || *other.Seeders > *winner.Seeders) {
				v := *other.Seeders
				winner.Seeders = &v
			}
			if other.Leechers != nil && (winner.Leechers == nil || *other.Leechers > *winner.Leechers) {
				v := *other.Leechers
				winner.Leechers = &v
			}
			kept[k] = winner
		}
	}
	out := make([]Release, 0, len(order))
	for _, k := range order {
		out = append(out, kept[k])
	}
	return out
}

func buildReleaseFromRaw(provider, subSource string, item map[string]any, includeRaw bool) Release {
	title := asStr(item["title"])
	magnet := asStr(item["magnet"])
	link := firstNonEmpty(asStr(item["url"]), asStr(item["torrent_url"]), asStr(item["link"]))
	sizeStr := asStr(item["size"])
	var sizeBytes *int64
	if f, ok := item["size_bytes"].(float64); ok && f > 0 {
		n := int64(f)
		sizeBytes = &n
	} else if sizeStr != "" {
		sizeBytes = parseHumanSize(sizeStr)
	}
	var seeders, leechers *int
	if f, ok := item["seeders"].(float64); ok {
		v := int(f)
		seeders = &v
	}
	if f, ok := item["leechers"].(float64); ok {
		v := int(f)
		leechers = &v
	}
	meta, _ := item["metadata"].(map[string]any)
	group := firstNonEmpty(asStr(item["group"]), asStr(meta["fansub"]), releaseGroupTitle(title))
	if strings.EqualFold(group, "unknown") {
		group = releaseGroupTitle(title)
	}
	pack := isSeasonPackTitle(title)
	if b, ok := item["is_season_pack"].(bool); ok {
		pack = b
	}
	ih := firstNonEmpty(strings.ToLower(asStr(item["info_hash"])), extractInfoHash(magnet))
	rel := Release{
		Provider:     provider,
		SubSource:    subSource,
		Title:        title,
		Magnet:       magnet,
		URL:          link,
		InfoHash:     ih,
		SizeBytes:    sizeBytes,
		Size:         sizeStr,
		Seeders:      seeders,
		Leechers:     leechers,
		PublishedAt:  firstNonEmpty(asStr(item["published_at"]), asStr(item["pub_date"])),
		IsSeasonPack: pack,
		Group:        group,
		Resolution:   releaseResolution(title, meta),
		Source:       releaseSource(title, meta),
		Subtitles:    subtitleKind(title, meta),
		VideoCodec:   releaseVideoCodec(title, meta),
	}
	if includeRaw {
		rel.Raw = item
	}
	return rel
}

// ---------- Anime Fetcher Client ----------

func (s *Service) fetcherBase(ctx context.Context, override string) string {
	if strings.TrimSpace(override) != "" {
		return strings.TrimRight(strings.TrimSpace(override), "/")
	}
	if cfg := s.loadSourceConfig(ctx, "anime_fetcher"); cfg.Options["base"] != "" {
		return strings.TrimRight(cfg.Options["base"], "/")
	}
	if cliCfg := s.loadCLIConfig(ctx); cliCfg.FetcherBase != "" {
		return strings.TrimRight(cliCfg.FetcherBase, "/")
	}
	if env := strings.TrimSpace(os.Getenv("LITEPAN_FETCHER_BASE")); env != "" {
		return strings.TrimRight(env, "/")
	}
	return defaultFetcherBase
}

func (s *Service) fetcherGet(ctx context.Context, base, endpoint string, q url.Values) (map[string]any, error) {
	u := strings.TrimRight(base, "/") + endpoint
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "litepan-cli")
	hc := http.Client{Timeout: 60 * time.Second, Transport: s.sourceTransport}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("连接 %s 失败：%w", base, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("GET %s 返回非 JSON（HTTP %d）", endpoint, resp.StatusCode)
	}
	if resp.StatusCode != 200 {
		detail := firstNonEmpty(asStr(payload["error"]), asStr(payload["detail"]), fmt.Sprintf("HTTP %d", resp.StatusCode))
		return nil, errors.New(detail)
	}
	return payload, nil
}

func (s *Service) animeFetcherRawSearch(ctx context.Context, base, query, source, sortBy string, page, scopePages int, filters map[string][]string, groupBy []string, format string) (map[string]any, error) {
	if source == "" {
		source = "nyaa"
	}
	if !validAnimeSources[source] {
		return nil, fmt.Errorf("未知 source：%s（可选 anime_garden / nyaa / sukebei）", source)
	}
	if sortBy == "" {
		sortBy = "relevance"
	}
	if !validAnimeSortBy[sortBy] {
		return nil, fmt.Errorf("未知 sort_by：%s（可选 relevance / quality / date / seeders）", sortBy)
	}
	if format == "" {
		format = "structured"
	}
	if !validAnimeFormats[format] {
		return nil, fmt.Errorf("未知 format：%s（可选 structured / legacy）", format)
	}
	if strings.TrimSpace(query) == "" {
		return nil, errors.New("搜索词不能为空")
	}
	if page <= 0 {
		page = 1
	}
	q := url.Values{
		"source": {source},
		"q":      {query},
		"sortBy": {sortBy},
		"page":   {strconv.Itoa(page)},
		"format": {format},
	}
	if scopePages > 0 {
		q.Set("scopePages", strconv.Itoa(scopePages))
	}
	for k, vs := range filters {
		q.Set("filter."+k, strings.Join(vs, ","))
	}
	if len(groupBy) > 0 {
		q.Set("groupBy", strings.Join(groupBy, ","))
	}
	payload, err := s.fetcherGet(ctx, base, "/api/search", q)
	if err != nil {
		return nil, err
	}
	if list, ok := payload["results"].([]any); ok {
		for _, item := range list {
			if m, ok := item.(map[string]any); ok {
				title := asStr(m["title"])
				m["is_season_pack"] = isSeasonPackTitle(title)
				if sb := parseHumanSize(asStr(m["size"])); sb != nil {
					m["size_bytes"] = *sb
				} else {
					m["size_bytes"] = nil
				}
			}
		}
	}
	return payload, nil
}

// ---------- Source Plugin Registry & Protocol (built-in + exec + http) ----------

type sourcePluginSpec struct {
	Name        string   `json:"name"`
	Kind        string   `json:"kind"`   // builtin | exec | http
	Target      string   `json:"target"` // executable path or HTTP base URL
	Description string   `json:"description"`
	Categories  []string `json:"categories"`
}

type sourcePluginConfig struct {
	Name    string            `json:"name"`
	Enabled bool              `json:"enabled"`
	Order   int               `json:"order"`
	Options map[string]string `json:"options"`
}

func (s *Service) listRegisteredPlugins(ctx context.Context) []sourcePluginSpec {
	out := []sourcePluginSpec{
		{
			Name:        "anime_fetcher",
			Kind:        "builtin",
			Target:      s.fetcherBase(ctx, ""),
			Description: "Anime releases via Nyaa / AnimeGarden / Sukebei (adult)",
			Categories:  []string{"anime", "adult"},
		},
	}
	if s.CLIState == nil {
		return out
	}
	entries, err := s.CLIState.ListKVPrefix(ctx, sourcePluginPrefix)
	if err != nil {
		return out
	}
	for _, e := range entries {
		var sp sourcePluginSpec
		if json.Unmarshal([]byte(e.Value), &sp) == nil && sp.Name != "" && sp.Name != "anime_fetcher" {
			out = append(out, sp)
		}
	}
	return out
}

func (s *Service) loadSourceConfig(ctx context.Context, name string) sourcePluginConfig {
	def := sourcePluginConfig{
		Name:    name,
		Enabled: name == "anime_fetcher",
		Order:   1,
		Options: map[string]string{},
	}
	if name != "anime_fetcher" {
		def.Enabled = true
		def.Order = 50
	}
	if s.CLIState == nil {
		return def
	}
	raw, ok, err := s.CLIState.GetKV(ctx, sourceCfgPrefix+name)
	if err != nil || !ok {
		return def
	}
	var cfg sourcePluginConfig
	if json.Unmarshal([]byte(raw), &cfg) != nil {
		return def
	}
	if cfg.Options == nil {
		cfg.Options = map[string]string{}
	}
	cfg.Name = name
	return cfg
}

func (s *Service) saveSourceConfig(ctx context.Context, cfg sourcePluginConfig) error {
	if s.CLIState == nil {
		return errors.New("CLI 状态存储未就绪")
	}
	b, _ := json.Marshal(cfg)
	return s.CLIState.SetKV(ctx, sourceCfgPrefix+cfg.Name, string(b))
}

func (s *Service) findPluginSpec(ctx context.Context, name string) (sourcePluginSpec, bool) {
	for _, sp := range s.listRegisteredPlugins(ctx) {
		if sp.Name == name {
			return sp, true
		}
	}
	return sourcePluginSpec{}, false
}

func pluginSupportsCategory(sp sourcePluginSpec, category string) bool {
	if category == "" {
		return true
	}
	for _, c := range sp.Categories {
		if c == category {
			return true
		}
	}
	return false
}

func (s *Service) pluginHealth(ctx context.Context, sp sourcePluginSpec, cfg sourcePluginConfig) map[string]any {
	switch sp.Kind {
	case "builtin":
		base := s.fetcherBase(ctx, cfg.Options["base"])
		payload, err := s.fetcherGet(ctx, base, "/api/health", nil)
		if err != nil {
			return map[string]any{"name": sp.Name, "ok": false, "detail": err.Error(), "base": base}
		}
		return map[string]any{"name": sp.Name, "ok": true, "detail": firstNonEmpty(asStr(payload["status"]), "ok"), "base": base}
	case "http":
		base := strings.TrimRight(firstNonEmpty(cfg.Options["base"], sp.Target), "/")
		payload, err := s.fetcherGet(ctx, base, "/health", nil)
		if err != nil {
			return map[string]any{"name": sp.Name, "ok": false, "detail": err.Error(), "base": base}
		}
		okVal, hasOK := payload["ok"].(bool)
		if !hasOK {
			okVal = true
		}
		return map[string]any{"name": sp.Name, "ok": okVal, "detail": firstNonEmpty(asStr(payload["detail"]), asStr(payload["status"]), "ok"), "base": base}
	case "exec":
		res, err := runExecPlugin(ctx, sp.Target, "health", map[string]any{"options": cfg.Options})
		if err != nil {
			return map[string]any{"name": sp.Name, "ok": false, "detail": err.Error()}
		}
		okVal, _ := res["ok"].(bool)
		return map[string]any{"name": sp.Name, "ok": okVal, "detail": asStr(res["detail"])}
	default:
		return map[string]any{"name": sp.Name, "ok": false, "detail": "unknown plugin kind: " + sp.Kind}
	}
}

func (s *Service) pluginSearch(ctx context.Context, sp sourcePluginSpec, cfg sourcePluginConfig, query, category, sortBy string, page int, includeRaw bool) ([]Release, []string, error) {
	switch sp.Kind {
	case "builtin":
		return s.searchAnimeFetcherPlugin(ctx, cfg, query, category, sortBy, page, includeRaw)
	case "http":
		base := strings.TrimRight(firstNonEmpty(cfg.Options["base"], sp.Target), "/")
		q := url.Values{"q": {query}, "page": {strconv.Itoa(max(1, page))}}
		if category != "" {
			q.Set("category", category)
		}
		if sortBy != "" {
			q.Set("sort_by", sortBy)
		}
		for k, v := range cfg.Options {
			if k != "base" {
				q.Set(k, v)
			}
		}
		payload, err := s.fetcherGet(ctx, base, "/search", q)
		if err != nil {
			return nil, nil, err
		}
		return parseExternalPluginResults(sp.Name, payload, includeRaw), toStringSlice(payload["warnings"]), nil
	case "exec":
		payload, err := runExecPlugin(ctx, sp.Target, "search", map[string]any{
			"query":    query,
			"category": category,
			"sort_by":  sortBy,
			"page":     max(1, page),
			"options":  cfg.Options,
		})
		if err != nil {
			return nil, nil, err
		}
		return parseExternalPluginResults(sp.Name, payload, includeRaw), toStringSlice(payload["warnings"]), nil
	default:
		return nil, nil, errors.New("不支持的插件类型：" + sp.Kind)
	}
}

func (s *Service) searchAnimeFetcherPlugin(ctx context.Context, cfg sourcePluginConfig, query, category, sortBy string, page int, includeRaw bool) ([]Release, []string, error) {
	base := s.fetcherBase(ctx, cfg.Options["base"])
	var subSources []string
	if category == "adult" {
		subSources = []string{"sukebei"}
	} else {
		rawSubs := firstNonEmpty(cfg.Options["sub_sources"], "nyaa,anime_garden")
		for _, part := range strings.Split(rawSubs, ",") {
			p := strings.TrimSpace(part)
			if p != "" && p != "sukebei" {
				if !validAnimeSources[p] {
					return nil, nil, fmt.Errorf("anime_fetcher 未知子源：%s", p)
				}
				subSources = append(subSources, p)
			}
		}
	}
	if len(subSources) == 0 {
		return nil, nil, errors.New("anime_fetcher 没有可用子源")
	}
	effectiveSort := firstNonEmpty(sortBy, cfg.Options["sort_by"], "seeders")
	if !validAnimeSortBy[effectiveSort] {
		return nil, nil, fmt.Errorf("无效 sort_by：%s", effectiveSort)
	}

	type subOut struct {
		sub  string
		rels []Release
		err  error
	}
	outs := make([]subOut, len(subSources))
	var wg sync.WaitGroup
	for i, sub := range subSources {
		wg.Add(1)
		go func(idx int, src string) {
			defer wg.Done()
			payload, err := s.animeFetcherRawSearch(ctx, base, query, src, effectiveSort, max(1, page), 0, nil, nil, "structured")
			if err != nil {
				outs[idx] = subOut{sub: src, err: err}
				return
			}
			var rels []Release
			if items, ok := payload["results"].([]any); ok {
				for _, raw := range items {
					if m, ok := raw.(map[string]any); ok {
						rels = append(rels, buildReleaseFromRaw("anime_fetcher", src, m, includeRaw))
					}
				}
			}
			outs[idx] = subOut{sub: src, rels: rels}
		}(i, sub)
	}
	wg.Wait()

	var all []Release
	var warnings []string
	allFailed := true
	for _, o := range outs {
		if o.err != nil {
			warnings = append(warnings, fmt.Sprintf("%s 失败：%s", o.sub, o.err))
			continue
		}
		allFailed = false
		all = append(all, o.rels...)
	}
	if allFailed {
		return nil, warnings, errors.New(strings.Join(warnings, "；"))
	}
	return all, warnings, nil
}

func runExecPlugin(ctx context.Context, target, action string, reqBody map[string]any) (map[string]any, error) {
	if strings.TrimSpace(target) == "" {
		return nil, errors.New("插件可执行文件路径为空")
	}
	cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, target, action)
	inBytes, _ := json.Marshal(reqBody)
	cmd.Stdin = bytes.NewReader(inBytes)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("插件执行失败：%s", msg)
	}
	var out map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		return nil, errors.New("插件未返回合法 JSON")
	}
	return out, nil
}

func parseExternalPluginResults(provider string, payload map[string]any, includeRaw bool) []Release {
	rawList, _ := payload["results"].([]any)
	out := make([]Release, 0, len(rawList))
	for _, item := range rawList {
		if m, ok := item.(map[string]any); ok {
			out = append(out, buildReleaseFromRaw(provider, asStr(m["sub_source"]), m, includeRaw))
		}
	}
	return out
}

func toStringSlice(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, x := range arr {
		if s, ok := x.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

// ---------- Source & Anime RPC handlers ----------

func (s *Service) sourceList(ctx context.Context, _ Request) (any, error) {
	specs := s.listRegisteredPlugins(ctx)
	rows := make([]map[string]any, 0, len(specs))
	for _, sp := range specs {
		cfg := s.loadSourceConfig(ctx, sp.Name)
		order := 0
		if cfg.Enabled {
			order = cfg.Order
		}
		rows = append(rows, map[string]any{
			"name":        sp.Name,
			"kind":        sp.Kind,
			"target":      sp.Target,
			"enabled":     cfg.Enabled,
			"order":       order,
			"installed":   true,
			"categories":  sp.Categories,
			"description": sp.Description,
			"options":     cfg.Options,
		})
	}
	sort.Slice(rows, func(i, j int) bool {
		ei, ej := rows[i]["enabled"].(bool), rows[j]["enabled"].(bool)
		if ei != ej {
			return ei
		}
		oi, oj := rows[i]["order"].(int), rows[j]["order"].(int)
		if oi != oj {
			return oi < oj
		}
		return rows[i]["name"].(string) < rows[j]["name"].(string)
	})
	return map[string]any{"count": len(rows), "sources": rows}, nil
}

type sourceToggleParams struct {
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
}

func (s *Service) sourceToggle(ctx context.Context, r Request) (any, error) {
	var p sourceToggleParams
	if err := decodeParams(r.Params, &p); err != nil || p.Name == "" {
		return nil, errors.New("请提供插件名")
	}
	if _, ok := s.findPluginSpec(ctx, p.Name); !ok {
		return nil, fmt.Errorf("未找到插件：%s", p.Name)
	}
	cfg := s.loadSourceConfig(ctx, p.Name)
	cfg.Enabled = p.Enabled
	if err := s.saveSourceConfig(ctx, cfg); err != nil {
		return nil, err
	}
	return map[string]any{"success": true, "name": p.Name, "enabled": p.Enabled}, nil
}

type sourceSetParams struct {
	Name  string            `json:"name"`
	Set   map[string]string `json:"set,omitempty"`
	Unset []string          `json:"unset,omitempty"`
}

func (s *Service) sourceSet(ctx context.Context, r Request) (any, error) {
	var p sourceSetParams
	if err := decodeParams(r.Params, &p); err != nil || p.Name == "" {
		return nil, errors.New("请提供插件名")
	}
	if _, ok := s.findPluginSpec(ctx, p.Name); !ok {
		return nil, fmt.Errorf("未找到插件：%s", p.Name)
	}
	cfg := s.loadSourceConfig(ctx, p.Name)
	for k, v := range p.Set {
		cfg.Options[k] = v
	}
	for _, k := range p.Unset {
		delete(cfg.Options, k)
	}
	if err := s.saveSourceConfig(ctx, cfg); err != nil {
		return nil, err
	}
	return map[string]any{"success": true, "name": p.Name, "enabled": cfg.Enabled, "options": cfg.Options}, nil
}

type sourceRegisterParams struct {
	Name        string   `json:"name"`
	Kind        string   `json:"kind"` // exec | http
	Target      string   `json:"target"`
	Description string   `json:"description,omitempty"`
	Categories  []string `json:"categories,omitempty"`
}

func (s *Service) sourceRegister(ctx context.Context, r Request) (any, error) {
	if s.CLIState == nil {
		return nil, errors.New("CLI 状态存储未就绪")
	}
	var p sourceRegisterParams
	if err := decodeParams(r.Params, &p); err != nil || strings.TrimSpace(p.Name) == "" || strings.TrimSpace(p.Target) == "" {
		return nil, errors.New("source register 需要插件名、--kind 与 --target")
	}
	if p.Name == "anime_fetcher" {
		return nil, errors.New("不能覆盖内置插件 anime_fetcher")
	}
	if p.Kind != "exec" && p.Kind != "http" {
		return nil, errors.New("--kind 只能是 exec 或 http")
	}
	if len(p.Categories) == 0 {
		p.Categories = []string{"anime", "movie", "tv"}
	}
	sp := sourcePluginSpec{
		Name:        strings.TrimSpace(p.Name),
		Kind:        p.Kind,
		Target:      strings.TrimSpace(p.Target),
		Description: p.Description,
		Categories:  p.Categories,
	}
	b, _ := json.Marshal(sp)
	if err := s.CLIState.SetKV(ctx, sourcePluginPrefix+sp.Name, string(b)); err != nil {
		return nil, err
	}
	cfg := s.loadSourceConfig(ctx, sp.Name)
	cfg.Enabled = true
	_ = s.saveSourceConfig(ctx, cfg)
	return map[string]any{"success": true, "plugin": sp}, nil
}

func (s *Service) sourceUnregister(ctx context.Context, r Request) (any, error) {
	if s.CLIState == nil {
		return nil, errors.New("CLI 状态存储未就绪")
	}
	var p sourceToggleParams
	if err := decodeParams(r.Params, &p); err != nil || p.Name == "" {
		return nil, errors.New("请提供要移除的插件名")
	}
	if p.Name == "anime_fetcher" {
		return nil, errors.New("内置插件不能移除，可用 source disable 停用")
	}
	_ = s.CLIState.DeleteKV(ctx, sourcePluginPrefix+p.Name)
	_ = s.CLIState.DeleteKV(ctx, sourceCfgPrefix+p.Name)
	return map[string]any{"success": true, "removed": p.Name}, nil
}

func (s *Service) sourceHealth(ctx context.Context, _ Request) (any, error) {
	specs := s.listRegisteredPlugins(ctx)
	var active []sourcePluginSpec
	for _, sp := range specs {
		if s.loadSourceConfig(ctx, sp.Name).Enabled {
			active = append(active, sp)
		}
	}
	results := make([]map[string]any, len(active))
	var wg sync.WaitGroup
	for i, sp := range active {
		wg.Add(1)
		go func(idx int, spec sourcePluginSpec) {
			defer wg.Done()
			results[idx] = s.pluginHealth(ctx, spec, s.loadSourceConfig(ctx, spec.Name))
		}(i, sp)
	}
	wg.Wait()
	ok := len(results) > 0
	for _, r := range results {
		if v, _ := r["ok"].(bool); !v {
			ok = false
		}
	}
	return map[string]any{"success": ok, "providers": results}, nil
}

type sourceSearchParams struct {
	Query     string   `json:"query"`
	Category  string   `json:"category,omitempty"`
	Providers []string `json:"providers,omitempty"`
	Page      int      `json:"page,omitempty"`
	SortBy    string   `json:"sort_by,omitempty"`
	Raw       bool     `json:"raw,omitempty"`
}

func (s *Service) sourceSearch(ctx context.Context, r Request) (any, error) {
	var p sourceSearchParams
	if err := decodeParams(r.Params, &p); err != nil || strings.TrimSpace(p.Query) == "" {
		return nil, errors.New("source search 需要搜索词")
	}
	if p.Category != "" && !validSourceCategories[p.Category] {
		return nil, fmt.Errorf("类别只能是 anime / movie / tv / adult，收到 %q", p.Category)
	}
	if p.Page <= 0 {
		p.Page = 1
	}

	var chosen []sourcePluginSpec
	if len(p.Providers) > 0 {
		for _, name := range p.Providers {
			sp, ok := s.findPluginSpec(ctx, name)
			if !ok {
				return nil, fmt.Errorf("未找到插件：%s", name)
			}
			chosen = append(chosen, sp)
		}
	} else {
		for _, sp := range s.listRegisteredPlugins(ctx) {
			if s.loadSourceConfig(ctx, sp.Name).Enabled {
				chosen = append(chosen, sp)
			}
		}
		sort.Slice(chosen, func(i, j int) bool {
			return s.loadSourceConfig(ctx, chosen[i].Name).Order < s.loadSourceConfig(ctx, chosen[j].Name).Order
		})
	}

	var matching []sourcePluginSpec
	var notes []string
	for _, sp := range chosen {
		if pluginSupportsCategory(sp, p.Category) {
			matching = append(matching, sp)
		} else {
			notes = append(notes, fmt.Sprintf("%s 不支持类别 %s，已跳过", sp.Name, p.Category))
		}
	}
	if len(matching) == 0 {
		if p.Category != "" {
			notes = append(notes, "没有启用的插件支持类别 "+p.Category)
		} else {
			notes = append(notes, "没有启用的插件")
		}
		return map[string]any{
			"success":   true,
			"query":     p.Query,
			"category":  p.Category,
			"page":      p.Page,
			"results":   []Release{},
			"providers": []any{},
			"notes":     notes,
		}, nil
	}

	type runRes struct {
		meta map[string]any
		rels []Release
		ok   bool
		err  string
	}
	runs := make([]runRes, len(matching))
	var wg sync.WaitGroup
	for i, sp := range matching {
		wg.Add(1)
		go func(idx int, spec sourcePluginSpec) {
			defer wg.Done()
			started := time.Now()
			rels, warnings, err := s.pluginSearch(ctx, spec, s.loadSourceConfig(ctx, spec.Name), p.Query, p.Category, p.SortBy, p.Page, p.Raw)
			dur := time.Since(started).Milliseconds()
			if err != nil {
				runs[idx] = runRes{
					meta: map[string]any{"name": spec.Name, "ok": false, "count": 0, "duration_ms": dur, "error": err.Error()},
					ok:   false,
					err:  err.Error(),
				}
				return
			}
			m := map[string]any{"name": spec.Name, "ok": true, "count": len(rels), "duration_ms": dur, "error": nil}
			if len(warnings) > 0 {
				m["warnings"] = warnings
			}
			runs[idx] = runRes{meta: m, rels: rels, ok: true}
		}(i, sp)
	}
	wg.Wait()

	batches := make([][]Release, 0, len(runs))
	provMetas := make([]map[string]any, 0, len(runs))
	anyOK := false
	var failMsgs []string
	for _, rr := range runs {
		provMetas = append(provMetas, rr.meta)
		if rr.ok {
			anyOK = true
			batches = append(batches, rr.rels)
		} else {
			failMsgs = append(failMsgs, fmt.Sprintf("%s：%s", rr.meta["name"], rr.err))
		}
	}

	out := map[string]any{
		"success":   anyOK,
		"query":     p.Query,
		"category":  p.Category,
		"page":      p.Page,
		"results":   mergeReleases(batches),
		"providers": provMetas,
	}
	if len(notes) > 0 {
		out["notes"] = notes
	}
	if !anyOK {
		out["error"] = "所有插件都失败了：" + strings.Join(failMsgs, "；")
	}
	return out, nil
}

type animeSearchParams struct {
	Query      string   `json:"query"`
	Source     string   `json:"source,omitempty"`
	SortBy     string   `json:"sort_by,omitempty"`
	Page       int      `json:"page,omitempty"`
	ScopePages int      `json:"scope_pages,omitempty"`
	Filters    []string `json:"filters,omitempty"`
	GroupBy    string   `json:"group_by,omitempty"`
	Format     string   `json:"format,omitempty"`
}

func (s *Service) animeSearch(ctx context.Context, r Request) (any, error) {
	var p animeSearchParams
	if err := decodeParams(r.Params, &p); err != nil || strings.TrimSpace(p.Query) == "" {
		return nil, errors.New("anime search 需要搜索词")
	}
	filters := map[string][]string{}
	for _, raw := range p.Filters {
		k, v, ok := strings.Cut(raw, "=")
		if !ok {
			return nil, fmt.Errorf("--filter 需要 field=value 形式：%s", raw)
		}
		k = strings.TrimSpace(k)
		if alias, found := animeFilterAliases[k]; found {
			k = alias
		}
		if !validAnimeFilters[k] {
			return nil, fmt.Errorf("不支持的筛选字段：%s", k)
		}
		for _, item := range strings.Split(v, ",") {
			item = strings.TrimSpace(item)
			if item != "" {
				filters[k] = append(filters[k], item)
			}
		}
	}
	var groupBy []string
	for _, g := range strings.Split(p.GroupBy, ",") {
		g = strings.TrimSpace(g)
		if g != "" {
			groupBy = append(groupBy, g)
		}
	}
	return s.animeFetcherRawSearch(ctx, s.fetcherBase(ctx, ""), p.Query, p.Source, p.SortBy, p.Page, p.ScopePages, filters, groupBy, p.Format)
}

type animeResolveParams struct {
	Query string `json:"query"`
}

func (s *Service) animeResolve(ctx context.Context, r Request) (any, error) {
	var p animeResolveParams
	if err := decodeParams(r.Params, &p); err != nil || strings.TrimSpace(p.Query) == "" {
		return nil, errors.New("anime resolve 需要搜索词")
	}
	return s.fetcherGet(ctx, s.fetcherBase(ctx, ""), "/api/anilist/resolve", url.Values{"q": {p.Query}})
}

func (s *Service) animeHealth(ctx context.Context, _ Request) (any, error) {
	base := s.fetcherBase(ctx, "")
	payload, err := s.fetcherGet(ctx, base, "/api/health", nil)
	if err != nil {
		return nil, err
	}
	payload["base"] = base
	payload["reachable"] = true
	return payload, nil
}
