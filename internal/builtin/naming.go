package builtin

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Deterministic media filename/directory parser & formatter aligned with litepan-cli naming.py.
// Extracts signals without guessing titles.

var (
	videoExts    = map[string]bool{".mkv": true, ".mp4": true, ".ts": true, ".m2ts": true, ".avi": true, ".rmvb": true, ".wmv": true, ".mov": true, ".flv": true, ".iso": true, ".m4v": true}
	subtitleExts = map[string]bool{".ass": true, ".ssa": true, ".srt": true, ".sub": true, ".idx": true, ".sup": true, ".vtt": true}
	metadataExts = map[string]bool{".nfo": true, ".jpg": true, ".png": true, ".webp": true, ".strm": true, ".txt": true}

	reTMDBTag    = regexp.MustCompile(`(?i)\{tmdb[-=:](\d+)\}`)
	reTMDBAltTag = regexp.MustCompile(`(?i)\[tmdb(?:id)?[-=:](\d+)\]`)
	reYearParen  = regexp.MustCompile(`\((\d{4})\)`)
	reSeasonDir  = regexp.MustCompile(`(?i)^(?:Season\s*(\d{1,3})|S(\d{1,3})|第\s*(\d{1,3})\s*[季部])$`)

	reSeasonHintS    = regexp.MustCompile(`(?:^|[^A-Za-z])S(\d{1,2})(?:$|[^\dEe])`)
	reSeasonHintWord = regexp.MustCompile(`(?i)Season\s*(\d{1,2})`)
	reSeasonHintCN   = regexp.MustCompile(`第\s*(\d{1,2})\s*[季期]`)
	reSeasonHintCNW  = regexp.MustCompile(`第\s*([一二三四五六七八九十]{1,3})\s*[季期]`)

	reSxxExx        = regexp.MustCompile(`(?i)s(\d{1,3})e(\d{1,4})`)
	reSeasonEpWords = regexp.MustCompile(`第\s*(\d{1,3})\s*季.*?第\s*(\d{1,4})\s*[话話集]`)
	reEpWords       = regexp.MustCompile(`第\s*(\d{1,4})\s*[话話集]`)
	reEpPrefix      = regexp.MustCompile(`\b(?:EP|E|Ep)[\s._-]?(\d{1,4})\b`)
	reBracketEp     = regexp.MustCompile(`[\[【]\s*(\d{1,4})(?:v\d)?\s*[\]】]`)
	reDashEp        = regexp.MustCompile(`\s[-–]\s*(\d{1,4})(?:v\d)?(?:\s|$)`)
	reTrailingEp    = regexp.MustCompile(`\S\s+(\d{1,3})(?:v\d)?$`)

	reQuality       = regexp.MustCompile(`(?i)\b(2160p|1080p|720p|480p|4K|8K|HDR10\+?|HDR|DoVi|Dolby[\s.]?Vision|BDRip|BluRay|BDRemux|WEB-?DL|WEBRip|HDTV|DVDRip|Remux|x264|x265|H\.?264|H\.?265|HEVC|AVC|AV1|FLAC|AAC|DTS(?:-HD)?|TrueHD|Atmos|Opus|10bit|8bit)\b`)
	reGroup         = regexp.MustCompile(`^[\[【]([^\]】]{2,30})[\]】]`)
	reLang          = regexp.MustCompile(`(?i)\b(GB|BIG5|CHS|CHT|JPSC|JPTC|SC|TC|简日|繁日|简体|繁體|繁体|中日双语|内封|内嵌)\b`)
	reVersionSuffix = regexp.MustCompile(`(?i)s\d{1,3}e\d{1,4}\s+-\s+([^\s].{0,30}?)\s*$`)
	reLangSuffix    = regexp.MustCompile(`^[A-Za-z]{2,6}(?:-[A-Za-z]{2,4})?$`)
	reIllegalChars  = regexp.MustCompile(`[/\\:*?"<>|\x00-\x1f]`)
	reMultiSpace    = regexp.MustCompile(`\s+`)

	cnNumerals = map[rune]int{
		'一': 1, '二': 2, '三': 3, '四': 4, '五': 5,
		'六': 6, '七': 7, '八': 8, '九': 9, '十': 10,
	}
)

func splitExt(name string) (string, string) {
	idx := strings.LastIndexByte(name, '.')
	if idx <= 0 || len(name)-idx > 6 {
		return name, ""
	}
	return name[:idx], strings.ToLower(name[idx:])
}

// splitMediaExt keeps subtitle language suffixes (.sc.ass, .JPSC.ass) in the extension.
func splitMediaExt(name string) (string, string) {
	stem, ext := splitExt(name)
	if !subtitleExts[ext] {
		return stem, ext
	}
	innerStem, innerExt := splitExt(stem)
	if len(innerExt) > 1 && reLangSuffix.MatchString(innerExt[1:]) {
		return innerStem, stem[len(innerStem):] + name[len(stem):]
	}
	return stem, ext
}

func classifyFileKind(name string, isDir bool) string {
	if isDir {
		return "dir"
	}
	_, ext := splitExt(name)
	switch {
	case videoExts[ext]:
		return "video"
	case subtitleExts[ext]:
		return "subtitle"
	case metadataExts[ext]:
		return "metadata"
	default:
		return "other"
	}
}

func parseTMDBID(name string) *int {
	if m := reTMDBTag.FindStringSubmatch(name); len(m) > 1 {
		v, err := strconv.Atoi(m[1])
		if err == nil {
			return &v
		}
	}
	if m := reTMDBAltTag.FindStringSubmatch(name); len(m) > 1 {
		v, err := strconv.Atoi(m[1])
		if err == nil {
			return &v
		}
	}
	return nil
}

func parseYear(name string) *int {
	if m := reYearParen.FindStringSubmatch(name); len(m) > 1 {
		v, err := strconv.Atoi(m[1])
		if err == nil {
			return &v
		}
	}
	return nil
}

func parseSeasonDir(name string) *int {
	trimmed := strings.TrimSpace(name)
	if strings.EqualFold(trimmed, "specials") {
		z := 0
		return &z
	}
	m := reSeasonDir.FindStringSubmatch(trimmed)
	if len(m) == 0 {
		return nil
	}
	for _, g := range m[1:] {
		if g != "" {
			v, err := strconv.Atoi(g)
			if err == nil {
				return &v
			}
		}
	}
	return nil
}

type ShowDir struct {
	Raw    string `json:"raw"`
	Title  string `json:"title"`
	Year   *int   `json:"year"`
	TMDBID *int   `json:"tmdb_id"`
	Tagged bool   `json:"tagged"`
}

func parseShowDir(name string) ShowDir {
	tmdbID := parseTMDBID(name)
	year := parseYear(name)
	title := reTMDBTag.ReplaceAllString(name, "")
	title = reTMDBAltTag.ReplaceAllString(title, "")
	title = reYearParen.ReplaceAllString(title, "")
	return ShowDir{
		Raw:    name,
		Title:  strings.Trim(title, " .-_"),
		Year:   year,
		TMDBID: tmdbID,
		Tagged: tmdbID != nil,
	}
}

func parseSeasonHint(text string) *int {
	for _, re := range []*regexp.Regexp{reSeasonHintS, reSeasonHintWord, reSeasonHintCN} {
		if m := re.FindStringSubmatch(text); len(m) > 1 {
			v, err := strconv.Atoi(m[1])
			if err == nil {
				return &v
			}
		}
	}
	if m := reSeasonHintCNW.FindStringSubmatch(text); len(m) > 1 {
		runes := []rune(m[1])
		if len(runes) == 1 {
			if v, ok := cnNumerals[runes[0]]; ok {
				return &v
			}
		} else if len(runes) == 2 && runes[0] == '十' {
			v := 10 + cnNumerals[runes[1]]
			return &v
		}
	}
	return nil
}

type EpisodeGuess struct {
	Name          string   `json:"name"`
	Stem          string   `json:"stem"`
	Ext           string   `json:"ext"`
	Kind          string   `json:"kind"`
	Season        *int     `json:"season"`
	SeasonHint    *int     `json:"season_hint"`
	Episode       *int     `json:"episode"`
	EpisodeSource string   `json:"episode_source"`
	Version       string   `json:"version"`
	Group         string   `json:"group"`
	Quality       []string `json:"quality"`
	Languages     []string `json:"languages"`
	TMDBID        *int     `json:"tmdb_id"`
}

func guessEpisode(name string, isDir ...bool) EpisodeGuess {
	dir := len(isDir) > 0 && isDir[0]
	stem, ext := splitMediaExt(name)
	g := EpisodeGuess{
		Name:      name,
		Stem:      stem,
		Ext:       ext,
		Kind:      classifyFileKind(name, dir),
		TMDBID:    parseTMDBID(name),
		Quality:   []string{},
		Languages: []string{},
	}
	probe := strings.ReplaceAll(stem, "_", " ")

	if m := reSxxExx.FindStringSubmatch(probe); len(m) > 2 {
		sn, _ := strconv.Atoi(m[1])
		en, _ := strconv.Atoi(m[2])
		g.Season, g.Episode, g.EpisodeSource = &sn, &en, "sxxexx"
	} else if m := reSeasonEpWords.FindStringSubmatch(probe); len(m) > 2 {
		sn, _ := strconv.Atoi(m[1])
		en, _ := strconv.Atoi(m[2])
		g.Season, g.Episode, g.EpisodeSource = &sn, &en, "season_episode_words"
	} else if m := reEpWords.FindStringSubmatch(probe); len(m) > 1 {
		en, _ := strconv.Atoi(m[1])
		g.Episode, g.EpisodeSource = &en, "episode_words"
	} else if m := reEpPrefix.FindStringSubmatch(probe); len(m) > 1 {
		en, _ := strconv.Atoi(m[1])
		g.Episode, g.EpisodeSource = &en, "ep_prefix"
	} else if m := reBracketEp.FindStringSubmatch(probe); len(m) > 1 {
		en, _ := strconv.Atoi(m[1])
		g.Episode, g.EpisodeSource = &en, "bracket"
	} else if m := reDashEp.FindStringSubmatch(probe); len(m) > 1 {
		en, _ := strconv.Atoi(m[1])
		g.Episode, g.EpisodeSource = &en, "dash"
	} else if m := reTrailingEp.FindStringSubmatch(probe); len(m) > 1 {
		en, _ := strconv.Atoi(m[1])
		g.Episode, g.EpisodeSource = &en, "trailing_number"
	}

	g.SeasonHint = parseSeasonHint(probe)
	if m := reVersionSuffix.FindStringSubmatch(stem); len(m) > 1 {
		g.Version = strings.TrimSpace(m[1])
	}
	if m := reGroup.FindStringSubmatch(stem); len(m) > 1 {
		g.Group = strings.TrimSpace(m[1])
	}
	seenQ := map[string]bool{}
	for _, m := range reQuality.FindAllString(probe, -1) {
		if !seenQ[m] {
			seenQ[m] = true
			g.Quality = append(g.Quality, m)
		}
	}
	sort.Strings(g.Quality)
	seenL := map[string]bool{}
	for _, m := range reLang.FindAllString(probe, -1) {
		if !seenL[m] {
			seenL[m] = true
			g.Languages = append(g.Languages, m)
		}
	}
	sort.Strings(g.Languages)
	return g
}

type companionGroup struct {
	video      EpisodeGuess
	companions []EpisodeGuess
}

func companionGroups(guesses []EpisodeGuess) ([]companionGroup, []EpisodeGuess) {
	groups := make([]companionGroup, 0)
	others := make([]EpisodeGuess, 0)
	for _, g := range guesses {
		if g.Kind == "video" {
			groups = append(groups, companionGroup{video: g})
		} else {
			others = append(others, g)
		}
	}
	var orphans []EpisodeGuess
	for _, item := range others {
		bestIdx := -1
		bestLen := -1
		for i := range groups {
			if strings.HasPrefix(item.Stem, groups[i].video.Stem) && len(groups[i].video.Stem) > bestLen {
				bestIdx = i
				bestLen = len(groups[i].video.Stem)
			}
		}
		if bestIdx < 0 {
			orphans = append(orphans, item)
		} else {
			groups[bestIdx].companions = append(groups[bestIdx].companions, item)
		}
	}
	return groups, orphans
}

func sanitizeFilename(name string) string {
	cleaned := reIllegalChars.ReplaceAllString(name, "")
	cleaned = reMultiSpace.ReplaceAllString(cleaned, " ")
	return strings.Trim(cleaned, " .")
}

func formatShowDir(title string, year *int, tmdbID *int) string {
	parts := []string{sanitizeFilename(title)}
	if year != nil && *year > 0 {
		parts = append(parts, fmt.Sprintf("(%d)", *year))
	}
	if tmdbID != nil && *tmdbID > 0 {
		parts = append(parts, fmt.Sprintf("{tmdb-%d}", *tmdbID))
	}
	return strings.Join(parts, " ")
}

func formatSeasonDir(season int) string {
	return fmt.Sprintf("Season %02d", season)
}

func formatEpisode(title string, season, episode int, ext string, year *int, version string) string {
	if ext != "" && !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	marker := fmt.Sprintf("S%02dE%02d", season, episode)
	if strings.TrimSpace(version) != "" {
		marker = marker + " - " + sanitizeFilename(version)
	}
	if year != nil && *year > 0 {
		return fmt.Sprintf("%s (%d) %s%s", sanitizeFilename(title), *year, marker, ext)
	}
	return fmt.Sprintf("%s - %s%s", sanitizeFilename(title), marker, ext)
}
