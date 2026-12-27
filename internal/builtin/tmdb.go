package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"litepan/internal/settings"
)

var defaultTMDBLanguages = []string{"zh-CN", "zh-TW", "en-US", "ja-JP"}

type tmdbCandidate struct {
	TMDBID           int               `json:"tmdb_id"`
	MediaType        string            `json:"media_type"`
	Title            string            `json:"title"`
	OriginalTitle    string            `json:"original_title"`
	Year             *int              `json:"year"`
	OriginalLanguage string            `json:"original_language"`
	OriginCountry    []string          `json:"origin_country"`
	Popularity       float64           `json:"popularity"`
	VoteAverage      float64           `json:"vote_average"`
	VoteCount        int               `json:"vote_count"`
	Overview         string            `json:"overview"`
	PosterPath       string            `json:"poster_path"`
	GenreIDs         []int             `json:"genre_ids"`
	Adult            bool              `json:"adult"`
	Translations     map[string]string `json:"translations,omitempty"`
}

type tmdbClient struct {
	token     string
	baseURL   string
	language  string
	transport http.RoundTripper
}

func (s *Service) newTMDBClient(overrideToken string) (*tmdbClient, error) {
	token := strings.TrimSpace(overrideToken)
	lang := "zh-CN"
	host := "https://api.themoviedb.org"
	var proxyURL string

	if s.StrmScrape != nil {
		cfg := s.StrmScrape.GetSettings()
		if token == "" {
			token = strings.TrimSpace(cfg.TmdbAPIKey)
		}
		if strings.TrimSpace(cfg.TmdbLanguage) != "" {
			lang = strings.TrimSpace(cfg.TmdbLanguage)
		}
		if strings.TrimSpace(cfg.TmdbAPIHost) != "" {
			host = strings.TrimSpace(cfg.TmdbAPIHost)
		}
		if cfg.ProxyEnabled && strings.TrimSpace(cfg.ProxyURL) != "" {
			proxyURL = buildProxyURL(cfg.ProxyURL, cfg.ProxyUsername, cfg.ProxyPassword)
		}
	} else if s.Settings != nil {
		if token == "" {
			token = strings.TrimSpace(s.Settings.String(settings.KeyMOTmdbAPIKey))
		}
		if l := strings.TrimSpace(s.Settings.String(settings.KeyMOTmdbLanguage)); l != "" {
			lang = l
		}
		if h := strings.TrimSpace(s.Settings.String(settings.KeyMOTmdbAPIHost)); h != "" {
			host = h
		}
	}
	if token == "" {
		token = strings.TrimSpace(os.Getenv("LITEPAN_TMDB_TOKEN"))
	}
	if token == "" {
		return nil, errors.New("未配置 TMDB 凭据：请在 LitePan 设置中填写 TMDB API Key，或运行 `litepan tmdb login`")
	}

	baseURL := strings.TrimRight(host, "/")
	if !strings.HasSuffix(baseURL, "/3") {
		baseURL += "/3"
	}

	tr := s.tmdbTransport
	if tr == nil && proxyURL != "" {
		if parsed, err := url.Parse(proxyURL); err == nil {
			tr = &http.Transport{Proxy: http.ProxyURL(parsed)}
		}
	}
	return &tmdbClient{token: token, baseURL: baseURL, language: lang, transport: tr}, nil
}

func buildProxyURL(raw, user, pass string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return raw
	}
	if user != "" {
		u.User = url.UserPassword(user, pass)
	}
	return u.String()
}

func isTMDBBearerToken(token string) bool {
	return strings.Count(token, ".") == 2 || len(token) > 64
}

func (c *tmdbClient) get(ctx context.Context, path string, params url.Values) (map[string]any, error) {
	if params == nil {
		params = url.Values{}
	}
	bearer := isTMDBBearerToken(c.token)
	if !bearer {
		params.Set("api_key", c.token)
	}
	endpoint := c.baseURL + path
	if enc := params.Encode(); enc != "" {
		endpoint += "?" + enc
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("构造 TMDB 请求失败：%w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "litepan-cli")
	if bearer {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	hc := http.Client{Timeout: 20 * time.Second, Transport: c.transport}
	resp, err := hc.Do(req)
	if err != nil {
		msg := err.Error()
		if !bearer && c.token != "" {
			msg = strings.ReplaceAll(msg, c.token, "***")
		}
		return nil, fmt.Errorf("请求 TMDB 失败：%s", msg)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == 401 {
		return nil, errors.New("TMDB token 无效或已过期（HTTP 401）")
	}
	if resp.StatusCode == 404 {
		return nil, fmt.Errorf("TMDB 上找不到该资源：%s", path)
	}
	if resp.StatusCode >= 400 {
		snippet := string(body)
		if len(snippet) > 200 {
			snippet = snippet[:200]
		}
		return nil, fmt.Errorf("TMDB 返回 HTTP %d：%s", resp.StatusCode, snippet)
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, errors.New("TMDB 返回了非 JSON 内容")
	}
	return out, nil
}

func tmdbYearOf(raw map[string]any) *int {
	d := firstNonEmpty(asStr(raw["release_date"]), asStr(raw["first_air_date"]))
	if len(d) >= 4 {
		if y, err := strconv.Atoi(d[:4]); err == nil && y > 0 {
			return &y
		}
	}
	return nil
}

func tmdbTitleOf(raw map[string]any) string {
	return firstNonEmpty(asStr(raw["title"]), asStr(raw["name"]))
}

func tmdbOrigTitleOf(raw map[string]any) string {
	return firstNonEmpty(asStr(raw["original_title"]), asStr(raw["original_name"]))
}

func tmdbFloat(v any) float64 {
	if f, ok := v.(float64); ok {
		return f
	}
	return 0
}

func tmdbInt(v any) int {
	return int(tmdbFloat(v))
}

func tmdbStringSlice(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return []string{}
	}
	out := make([]string, 0, len(arr))
	for _, x := range arr {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func tmdbIntSlice(v any) []int {
	arr, ok := v.([]any)
	if !ok {
		return []int{}
	}
	out := make([]int, 0, len(arr))
	for _, x := range arr {
		out = append(out, tmdbInt(x))
	}
	return out
}

func (c *tmdbClient) search(ctx context.Context, query, mediaType string, year *int, language string, limit int, withTranslations bool) ([]tmdbCandidate, error) {
	if mediaType == "" {
		mediaType = "multi"
	}
	if limit <= 0 {
		limit = 10
	}
	endpoint := "/search/multi"
	if mediaType != "multi" {
		endpoint = "/search/" + mediaType
	}
	q := url.Values{
		"query":         {query},
		"language":      {firstNonEmpty(language, c.language)},
		"include_adult": {"false"},
	}
	if year != nil && *year > 0 {
		ys := strconv.Itoa(*year)
		q.Set("year", ys)
		q.Set("first_air_date_year", ys)
	}
	payload, err := c.get(ctx, endpoint, q)
	if err != nil {
		return nil, err
	}
	rawList, _ := payload["results"].([]any)
	out := make([]tmdbCandidate, 0, min(len(rawList), limit))
	for _, item := range rawList {
		if len(out) >= limit {
			break
		}
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		kind := asStr(m["media_type"])
		if kind == "" && (mediaType == "movie" || mediaType == "tv") {
			kind = mediaType
		}
		if kind != "movie" && kind != "tv" {
			continue
		}
		overview := asStr(m["overview"])
		if len([]rune(overview)) > 300 {
			overview = string([]rune(overview)[:300])
		}
		adult, _ := m["adult"].(bool)
		cand := tmdbCandidate{
			TMDBID:           tmdbInt(m["id"]),
			MediaType:        kind,
			Title:            tmdbTitleOf(m),
			OriginalTitle:    tmdbOrigTitleOf(m),
			Year:             tmdbYearOf(m),
			OriginalLanguage: asStr(m["original_language"]),
			OriginCountry:    tmdbStringSlice(m["origin_country"]),
			Popularity:       math.Round(tmdbFloat(m["popularity"])*100) / 100,
			VoteAverage:      tmdbFloat(m["vote_average"]),
			VoteCount:        tmdbInt(m["vote_count"]),
			Overview:         overview,
			PosterPath:       asStr(m["poster_path"]),
			GenreIDs:         tmdbIntSlice(m["genre_ids"]),
			Adult:            adult,
		}
		if withTranslations {
			cand.Translations = c.titles(ctx, cand.TMDBID, cand.MediaType)
		}
		out = append(out, cand)
	}
	return out, nil
}

func (c *tmdbClient) titles(ctx context.Context, tmdbID int, mediaType string) map[string]string {
	out := map[string]string{}
	for _, lang := range defaultTMDBLanguages {
		payload, err := c.get(ctx, fmt.Sprintf("/%s/%d", mediaType, tmdbID), url.Values{"language": {lang}})
		if err != nil {
			continue
		}
		if t := tmdbTitleOf(payload); t != "" {
			out[lang] = t
		}
	}
	return out
}

func (c *tmdbClient) show(ctx context.Context, tmdbID int, mediaType string, withTitles bool) (map[string]any, error) {
	payload, err := c.get(ctx, fmt.Sprintf("/%s/%d", mediaType, tmdbID), url.Values{
		"language":           {c.language},
		"append_to_response": {"external_ids"},
	})
	if err != nil {
		return nil, err
	}
	adult, _ := payload["adult"].(bool)
	genres := []map[string]any{}
	if rawGenres, ok := payload["genres"].([]any); ok {
		for _, g := range rawGenres {
			if gm, ok := g.(map[string]any); ok {
				genres = append(genres, map[string]any{"id": tmdbInt(gm["id"]), "name": asStr(gm["name"])})
			}
		}
	}
	out := map[string]any{
		"tmdb_id":           tmdbID,
		"media_type":        mediaType,
		"title":             tmdbTitleOf(payload),
		"original_title":    tmdbOrigTitleOf(payload),
		"year":              tmdbYearOf(payload),
		"original_language": asStr(payload["original_language"]),
		"overview":          asStr(payload["overview"]),
		"poster_path":       asStr(payload["poster_path"]),
		"status":            asStr(payload["status"]),
		"adult":             adult,
		"genres":            genres,
		"external_ids":      payload["external_ids"],
	}
	if mediaType == "tv" {
		out["number_of_seasons"] = tmdbInt(payload["number_of_seasons"])
		out["number_of_episodes"] = tmdbInt(payload["number_of_episodes"])
		seasons := []map[string]any{}
		if rawSeasons, ok := payload["seasons"].([]any); ok {
			for _, s := range rawSeasons {
				if sm, ok := s.(map[string]any); ok {
					sn := tmdbInt(sm["season_number"])
					seasons = append(seasons, map[string]any{
						"season_number": sn,
						"name":          asStr(sm["name"]),
						"episode_count": tmdbInt(sm["episode_count"]),
						"air_date":      asStr(sm["air_date"]),
						"folder":        formatSeasonDir(sn),
					})
				}
			}
		}
		out["seasons"] = seasons
	}
	if withTitles {
		out["translations"] = c.titles(ctx, tmdbID, mediaType)
	}
	return out, nil
}

func (c *tmdbClient) season(ctx context.Context, tmdbID, seasonNum int, language string) (map[string]any, error) {
	payload, err := c.get(ctx, fmt.Sprintf("/tv/%d/season/%d", tmdbID, seasonNum), url.Values{
		"language": {firstNonEmpty(language, c.language)},
	})
	if err != nil {
		return nil, err
	}
	eps := []map[string]any{}
	if rawEps, ok := payload["episodes"].([]any); ok {
		for _, e := range rawEps {
			if em, ok := e.(map[string]any); ok {
				ov := asStr(em["overview"])
				if len([]rune(ov)) > 200 {
					ov = string([]rune(ov)[:200])
				}
				eps = append(eps, map[string]any{
					"episode_number": tmdbInt(em["episode_number"]),
					"name":           asStr(em["name"]),
					"air_date":       asStr(em["air_date"]),
					"runtime":        tmdbInt(em["runtime"]),
					"overview":       ov,
				})
			}
		}
	}
	return map[string]any{
		"tmdb_id":       tmdbID,
		"season_number": seasonNum,
		"name":          asStr(payload["name"]),
		"air_date":      asStr(payload["air_date"]),
		"episodes":      eps,
	}, nil
}

// ---------- TMDB RPC handlers ----------

type tmdbSearchParams struct {
	Query        string `json:"query"`
	MediaType    string `json:"media_type,omitempty"`
	Year         *int   `json:"year,omitempty"`
	Language     string `json:"language,omitempty"`
	Limit        int    `json:"limit,omitempty"`
	Translations bool   `json:"translations,omitempty"`
}

func (s *Service) tmdbSearch(ctx context.Context, r Request) (any, error) {
	var p tmdbSearchParams
	if err := decodeParams(r.Params, &p); err != nil || strings.TrimSpace(p.Query) == "" {
		return nil, errors.New("tmdb search 需要搜索词")
	}
	client, err := s.newTMDBClient("")
	if err != nil {
		return nil, err
	}
	cands, err := client.search(ctx, p.Query, p.MediaType, p.Year, p.Language, p.Limit, p.Translations)
	if err != nil {
		return nil, err
	}
	return map[string]any{"query": p.Query, "count": len(cands), "results": cands}, nil
}

type tmdbShowParams struct {
	TMDBID    int    `json:"tmdb_id"`
	MediaType string `json:"media_type,omitempty"`
	NoTitles  bool   `json:"no_titles,omitempty"`
}

func (s *Service) tmdbShow(ctx context.Context, r Request) (any, error) {
	var p tmdbShowParams
	if err := decodeParams(r.Params, &p); err != nil || p.TMDBID <= 0 {
		return nil, errors.New("tmdb show 需要有效的 TMDB ID")
	}
	if p.MediaType == "" {
		p.MediaType = "tv"
	}
	client, err := s.newTMDBClient("")
	if err != nil {
		return nil, err
	}
	return client.show(ctx, p.TMDBID, p.MediaType, !p.NoTitles)
}

type tmdbSeasonParams struct {
	TMDBID       int    `json:"tmdb_id"`
	SeasonNumber int    `json:"season_number"`
	Language     string `json:"language,omitempty"`
}

func (s *Service) tmdbSeason(ctx context.Context, r Request) (any, error) {
	var p tmdbSeasonParams
	if err := decodeParams(r.Params, &p); err != nil || p.TMDBID <= 0 || p.SeasonNumber < 0 {
		return nil, errors.New("tmdb season 需要 TMDB ID 与季号")
	}
	client, err := s.newTMDBClient("")
	if err != nil {
		return nil, err
	}
	return client.season(ctx, p.TMDBID, p.SeasonNumber, p.Language)
}

type tmdbNameParams struct {
	TMDBID    int    `json:"tmdb_id"`
	MediaType string `json:"media_type,omitempty"`
	Language  string `json:"language,omitempty"`
	Season    *int   `json:"season,omitempty"`
	Ext       string `json:"ext,omitempty"`
}

func (s *Service) tmdbName(ctx context.Context, r Request) (any, error) {
	var p tmdbNameParams
	if err := decodeParams(r.Params, &p); err != nil || p.TMDBID <= 0 {
		return nil, errors.New("tmdb name 需要有效的 TMDB ID")
	}
	if p.MediaType == "" {
		p.MediaType = "tv"
	}
	if p.Ext == "" {
		p.Ext = ".mkv"
	}
	client, err := s.newTMDBClient("")
	if err != nil {
		return nil, err
	}
	info, err := client.show(ctx, p.TMDBID, p.MediaType, true)
	if err != nil {
		return nil, err
	}
	title := asStr(info["title"])
	if p.Language != "" {
		if trans, ok := info["translations"].(map[string]string); ok {
			if t := trans[p.Language]; t != "" {
				title = t
			}
		}
	}
	year, _ := info["year"].(*int)
	idVal := p.TMDBID
	out := map[string]any{
		"tmdb_id":      p.TMDBID,
		"media_type":   p.MediaType,
		"title":        title,
		"year":         year,
		"show_dir":     formatShowDir(title, year, &idVal),
		"translations": info["translations"],
	}
	if p.Season != nil {
		sinfo, err := client.season(ctx, p.TMDBID, *p.Season, p.Language)
		if err != nil {
			return nil, err
		}
		out["season_dir"] = formatSeasonDir(*p.Season)
		epsOut := []map[string]any{}
		if eps, ok := sinfo["episodes"].([]map[string]any); ok {
			for _, ep := range eps {
				epNum, _ := ep["episode_number"].(int)
				epsOut = append(epsOut, map[string]any{
					"episode_number": epNum,
					"filename":       formatEpisode(title, *p.Season, epNum, p.Ext, year, ""),
					"name":           ep["name"],
				})
			}
		}
		out["episodes"] = epsOut
	}
	return out, nil
}

func (s *Service) tmdbLangs(_ context.Context, _ Request) (any, error) {
	return map[string]any{"languages": defaultTMDBLanguages}, nil
}

func (s *Service) tmdbLogin(ctx context.Context, r Request) (any, error) {
	token := strings.TrimSpace(r.Text)
	if token == "" {
		return nil, errors.New("请提供 TMDB API Key 或 Read Access Token")
	}
	if s.Settings == nil {
		return nil, errors.New("系统设置服务未就绪")
	}
	client, err := s.newTMDBClient(token)
	if err != nil {
		return nil, err
	}
	if _, err := client.search(ctx, "test", "multi", nil, "", 1, false); err != nil {
		return nil, fmt.Errorf("token 校验失败：%w", err)
	}
	if err := s.Settings.Update(ctx, map[string]string{settings.KeyMOTmdbAPIKey: token}); err != nil {
		return nil, err
	}
	return map[string]any{"success": true, "stored_in": "litepan_settings"}, nil
}
