package builtin

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
)

// Orca-style clean, borderless, AI-native CLI help and human output.

const usage = `litepan

Usage: litepan <command> [options]

Core:
  serve                Start LitePan HTTP server (default with no args)
  status               Show service version, account state, and share cookie
  config               Show or update CLI preferences and ignore rules
  login                Sign in to a remote HTTPS LitePan server
  logout               Clear saved remote admin session

Media & Organize:
  intake               Triage staging folder (strip noise, group, pair subtitles)
  explain              Show step-by-step noise strip trace and fallback queries
  scan                 Scan a media library for show folders, tags, and episodes
  doctor               Check libraries for splits, collisions, duplicates, loose files
  tmdb                 Search TMDB, inspect seasons, generate canonical names, set token
  organize             Plan, validate, apply, audit, and undo file operations

Files:
  ls                   List directory entries (--parse adds episode signals)
  tree                 Print directory tree up to --depth
  find                 Search files and directories by keyword
  mkdir                Create directory (dry-run unless --commit)
  mv                   Move or relocate entry (dry-run unless --commit)
  rename               Rename entry in place (dry-run unless --commit)
  rm                   Move entries to 115 recycle bin (dry-run unless --commit)

Acquire:
  share                Preview or transfer 115 share links and manage share cookie
  source               Unified multi-plugin torrent/magnet search and plugin registry
  anime                Raw anime fetcher search, filters, and AniList/Bangumi resolve
  offline              Submit, monitor, list, and remove offline downloads
  sub                  Manage and run Mikan RSS seasonal anime subscriptions
  upload               Stream local files and subtitles to cloud storage

Publish:
  task                 Targeted publish, path-to-Emby bindings, jobs, health, pipeline
  strm                 Manage STRM tasks, directory generation, and metadata scraping
  cache                Inspect, refresh, stop, or clear directory cache
  emby                 Inspect and refresh Emby libraries

Agent & Gateway:
  gateway              Manage built-in HTTP gateway queue, async jobs, and legacy import
  portal               Manage friend request portal users (local Unix socket only)
  skill                List, install, or check embedded English Agent skills
  --skill [ref]        Print embedded SKILL.md or a reference doc to stdout

Global options (accepted anywhere before --):
  --account ID         Target LitePan account ID (default: 1)
  --host URL           Remote HTTPS LitePan base URL, or 'local' for Unix socket
  --json               Emit a single machine-readable JSON document on stdout
  --quiet, -q          Suppress non-essential output
  --version, -V        Print version
  --help, -h           Show help

Run 'litepan <command> --help' for command-specific usage.
`

var commandHelps = map[string]string{
	"serve": `litepan serve

Usage: litepan [serve] [options]

Options:
  --listen ADDR          HTTP listen address (default: :5211)
  --data-dir PATH        Data directory for database, keys, and local CLI socket
  --strm-dir PATH        STRM output directory
  --gateway-listen ADDR  Optional built-in HTTP gateway & portal listen addr(s), e.g. :8765
`,
	"gateway": `litepan gateway

Usage: litepan gateway <subcommand> [options]

Subcommands:
  queue                List friend request queue items (--status pending|done|rejected)
  resolve ID           Update a queue item (--status done|rejected|pending, --note TEXT)
  jobs                 List async gateway /run jobs (--limit N)
  job ID               Inspect a specific gateway async job
  import               Import legacy queue.json / jobs.json / users.json (local only)
`,
	"portal": `litepan portal

Usage: litepan portal user <list|add|del> [options]

Subcommands (local Unix socket only):
  user list            List friend request portal usernames
  user add NAME        Create or reset a portal user (--password/-p PASS; random if omitted)
  user del NAME        Remove a portal user
`,
	"status": `litepan status

Usage: litepan status [options]

Shows LitePan version, selected account driver/auth state, and whether a 115 share cookie is configured.
`,
	"config": `litepan config

Usage: litepan config [options]

Options:
  --set-host URL             Save default remote HTTPS host in remote.json
  --clear-host               Remove saved remote host (revert to local Unix socket)
  --set-account ID           Save default account ID in remote.json
  --set-fetcher URL          Set anime_fetcher base URL in LitePan cli_kv
  --set-verify-attempts N    Set post-write verification attempts
  --set-pipeline-cache ID    Set default cache config ID for task pipeline
  --set-pipeline-strm ID     Set default STRM task ID for task pipeline
  --set-pipeline-emby ID     Set default Emby library ID for task pipeline
  --add-ignore PATTERN       Add directory glob ignored by scan/doctor/plan (repeatable)
  --remove-ignore PATTERN    Remove an ignored directory glob (repeatable)
`,
	"login": `litepan login

Usage: litepan login --host https://... [options]

Options:
  --host URL           Remote HTTPS LitePan base URL
  -u, --username USER  Admin username (default: admin)
  -p, --password PASS  Admin password (or pipe via stdin)
  --code CODE          Two-factor TOTP code or recovery code
`,
	"logout": `litepan logout

Usage: litepan logout

Clears the saved remote admin_session cookie from remote.json.
`,
	"intake": `litepan intake

Usage: litepan intake STAGING_PATH [options]

Options:
  --show-skipped       Include unlikely_tmdb items (ISOs, archives, torrents)
  --min-size-mb N      Ignore files smaller than N MiB
  --no-descend         Do not penetrate single-video 115 wrapper directories
  --refresh            Bypass directory cache
`,
	"explain": `litepan explain

Usage: litepan explain TARGET [options]

Options:
  --name               Treat TARGET as a raw filename offline (no server call)
`,
	"scan": `litepan scan

Usage: litepan scan LIBRARY_PATH [options]

Options:
  -d, --depth N        Directory scan depth (default: 3)
  --untagged-only      Only return shows missing {tmdb-xxx}
  --summary            Omit per-file episode listings
  --ignore PATTERN     Directory glob to skip (repeatable)
  --refresh            Bypass directory cache
`,
	"doctor": `litepan doctor

Usage: litepan doctor [LIBRARY_PATH...] [options]

Options:
  -s, --severity LVL   Minimum severity: error, warn (default), info
  --verify-tmdb        Query TMDB to distinguish movie/tv collisions from real splits
  --ignore PATTERN     Directory glob to skip (repeatable)
  --refresh            Bypass directory cache
`,
	"tmdb": `litepan tmdb

Usage: litepan tmdb <subcommand> [options]

Subcommands:
  search QUERY         Search TMDB (--type multi|tv|movie, --year YYYY, --lang, --limit, --translations)
  show ID              Inspect work details, seasons, and translations (--type tv|movie, --no-titles)
  season ID SEASON     List episodes for a TV season (--lang)
  name ID              Generate canonical show/season/episode names (--type, --lang, --season, --ext)
  langs                List default translation languages
  login                Validate and store TMDB API key/token in LitePan settings (local Unix socket only)
`,
	"organize": `litepan organize

Usage: litepan organize <subcommand> [options]

Subcommands:
  plan SOURCE          Generate a skeleton plan (-o FILE, --library, --depth, --only-untagged, --ignore, --refresh)
  validate FILE        Validate plan JSON schema, deps, cycles, and unfilled actions offline
  apply FILE           Dry-run or execute a plan (--commit, --no-verify, --keep-going, --publish, --detach, --title)
  history              List committed operation journals (--limit N)
  journal              Alias for history
  undo [JOURNAL_ID]    Roll back the latest or specified journal (--commit)
`,
	"ls": `litepan ls

Usage: litepan ls [PATH] [options]

Options:
  --id ID              List by cloud directory ID
  --dirs               Only include directories
  --parse              Include deterministic episode/subtitle parse metadata
  --refresh            Bypass directory cache
`,
	"tree": `litepan tree

Usage: litepan tree [PATH] [options]

Options:
  -d, --depth N        Maximum depth (default: 2)
  --refresh            Bypass directory cache
`,
	"find": `litepan find

Usage: litepan find KEYWORD [options]

Options:
  --under PATH         Search root path (default: /)
  -d, --depth N        Maximum depth (default: 3)
  --dirs               Only include directories
  --refresh            Bypass directory cache
`,
	"mkdir": `litepan mkdir

Usage: litepan mkdir PATH [--commit]
`,
	"mv": `litepan mv

Usage: litepan mv SOURCE DEST [options]

Options:
  --id ID              Identify source by cloud file ID (then pass only DEST)
  --as NAME            Rename during move
  --no-create          Fail if destination directory does not exist
  --commit             Apply changes (dry-run by default)
`,
	"rename": `litepan rename

Usage: litepan rename PATH NEW_NAME [options]

Options:
  --id ID              Identify entry by cloud file ID (then pass only NEW_NAME)
  --commit             Apply changes (dry-run by default)
`,
	"rm": `litepan rm

Usage: litepan rm PATH... [--commit]

Moves entries to the 115 recycle bin (dry-run unless --commit).
`,
	"share": `litepan share

Usage: litepan share <subcommand> [options]

Subcommands:
  ls TEXT|-            Inspect 115 share contents (--password/-p CODE, --cid ID)
  save TEXT|-          Preview or transfer top-level share items (--to /Dir, --password/-p, --commit)
  login                Read 115 web cookie from stdin pipe and store encrypted (local Unix socket only)
  logout               Remove stored 115 web cookie (local Unix socket only)
`,
	"source": `litepan source

Usage: litepan source <subcommand> [options]

Subcommands:
  search QUERY         Query enabled plugins (--category/-c, --provider/-p, --page, --sort-by, --raw)
  list                 List built-in and registered source plugins
  health               Check health of all enabled plugins
  enable NAME          Enable a plugin
  disable NAME         Disable a plugin
  set NAME K=V...      Set plugin options (--unset KEY)
  register NAME        Register external plugin (--kind exec|http, --target PATH|URL, --categories, --description)
  unregister NAME      Remove an external plugin
`,
	"anime": `litepan anime

Usage: litepan anime <subcommand> [options]

Subcommands:
  search QUERY         Raw fetcher search (--source/-s, --sort-by, --page, --scope-pages, --filter K=V, --group-by, --format)
  resolve QUERY        Resolve anime titles via AniList/Bangumi
  health               Check anime_fetcher service health
`,
	"offline": `litepan offline

Usage: litepan offline <subcommand> [options]

Subcommands:
  caps                 Show offline download capabilities
  add URL...           Submit offline tasks (--dest/-d PATH, --provider, --wait, --timeout)
  wait TASK_ID...      Wait for offline tasks to finish (--timeout)
  list                 List offline tasks (--refresh)
  rm TASK_ID...        Remove offline tasks
`,
	"sub": `litepan sub

Usage: litepan sub <subcommand> [options]

Subcommands:
  list                 List saved Mikan RSS anime subscriptions
  add ID               Create or update subscription (--title, --tmdb, --rss, --season, --episode-offset, --filter, --dest, --subgroup, --year)
  remove ID            Delete a subscription
  check [ID]           Check RSS feeds for unseen items (--proxy URL)
  run [ID]             Dry-run or execute download/organize/publish (--commit, --publish, --detach, --timeout, --proxy)
  record ID            Manually mark an item downloaded (--hash INFO_HASH, --ep N)
`,
	"upload": `litepan upload

Usage: litepan upload <subcommand> [options]

Subcommands:
  add SRC...           Stream local files (--dest/-d PATH, -r, --flat, --name, --on-conflict, --include, --exclude, --keep-junk, --no-create, --commit, --no-wait, --timeout, --interval, --retry)
  list                 List upload tasks (--status, --active, --all, --limit)
  pause TASK_ID...     Pause upload tasks
  resume TASK_ID...    Resume upload tasks
  rm TASK_ID...        Remove upload tasks (--delete-file)
  clean                Clean finished tasks (--status, --all)
  concurrency [N]      Show or set upload concurrency
`,
	"task": `litepan task

Usage: litepan task <subcommand> [options]

Subcommands:
  publish PATH...      Targeted STRM + scrape + Emby publish (--emby-library, --config-id, --skip-strm, --skip-scrape, --skip-emby, --detach, --timeout)
  pipeline             Whole-library cache -> STRM -> scrape -> Emby (--strm-task, --cache-config, --emby-library, --skip-scrape, --skip-emby, --timeout)
  bindings [ACTION]    Manage path-to-Emby library bindings (list | set PATH LIB_ID [--config-id] | rm PATH)
  job [JOB_ID]         Inspect latest or specified background publish job
  jobs                 List recent background publish jobs (--limit N)
  list                 List cache, STRM, media-organize, and automation tasks
  health               Inspect task and account health
`,
	"strm": `litepan strm

Usage: litepan strm <subcommand> [options]

Subcommands:
  list                 List STRM tasks
  run TASK_ID          Start STRM scan (--mode auto|full|branch, --wait, --timeout)
  stop TASK_ID         Stop STRM scan
  toggle TASK_ID       Enable or disable STRM task
  settings             View or update STRM settings (--set-base-url URL)
  dir-status PATH      Inspect STRM coverage for a directory
  generate-here PATH   Generate STRM files for one directory
  scrape <action>      Manage metadata scraping (run|stop|progress|items|rematch|rescrape|mark-normal|reindex|settings)
`,
	"cache": `litepan cache

Usage: litepan cache <subcommand> [options]

Subcommands:
  list                 List cache-retention configs
  refresh CONFIG_ID    Trigger cache refresh
  stop CONFIG_ID       Stop running cache refresh
  stats                Show directory cache statistics
  clear                Clear directory cache (--yes)
`,
	"emby": `litepan emby

Usage: litepan emby <subcommand> [options]

Subcommands:
  libraries            List Emby libraries (--config-id ID)
  refresh              Refresh Emby library (--library/-l ID, --mode, --config-id ID)
  test                 Test Emby connectivity
  config               Show redacted Emby configuration
`,
	"skill": `litepan skill

Usage: litepan skill <subcommand> [options]

Subcommands:
  list                 List embedded English skill references and local-env status
  install [DIR]        Install embedded skill into an agent skills root (--stub, --force)
  status               Verify installed skills across agent roots (--root DIR)

Tip: run 'litepan --skill' or 'litepan --skill <ref>' to print skill content directly.
`,
}

func helpFor(cmd string) string {
	if h, ok := commandHelps[cmd]; ok {
		return h
	}
	return usage
}

func formatBytes(b int64) string {
	if b < 0 {
		return "-"
	}
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit && exp < 4; n /= unit {
		div *= unit
		exp++
	}
	suffixes := []string{"KiB", "MiB", "GiB", "TiB", "PiB"}
	return fmt.Sprintf("%.1f %s", float64(b)/float64(div), suffixes[exp])
}

func newTabWriter() *tabwriter.Writer {
	return tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
}

func printHuman(cmd string, data json.RawMessage) {
	switch cmd {
	case "status":
		var st map[string]any
		if json.Unmarshal(data, &st) == nil {
			tw := newTabWriter()
			fmt.Fprintf(tw, "version\t%s\n", asStr(st["version"]))
			fmt.Fprintf(tw, "account\t%v\n", st["account_id"])
			if d := asStr(st["driver_type"]); d != "" {
				fmt.Fprintf(tw, "driver\t%s\n", d)
			}
			if a := asStr(st["auth_status"]); a != "" {
				fmt.Fprintf(tw, "auth\t%s\n", a)
			}
			fmt.Fprintf(tw, "share_cookie\t%v\n", st["share_cookie_configured"])
			_ = tw.Flush()
			return
		}

	case "ls", "share ls", "share save":
		var list struct {
			Items       []Item `json:"items"`
			Destination string `json:"destination"`
			Committed   bool   `json:"committed"`
		}
		if json.Unmarshal(data, &list) == nil && list.Items != nil {
			if list.Destination != "" {
				mode := "dry-run"
				if list.Committed {
					mode = "committed"
				}
				fmt.Printf("%s -> %s (%d items)\n", mode, list.Destination, len(list.Items))
			}
			tw := newTabWriter()
			for _, item := range list.Items {
				name := item.Name
				size := formatBytes(item.Size)
				if item.IsDir {
					name += "/"
					size = "dir"
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\n", name, size, item.ID)
			}
			_ = tw.Flush()
			return
		}

	case "tree", "find":
		var resp struct {
			Items []WalkEntry `json:"items"`
		}
		if json.Unmarshal(data, &resp) == nil {
			tw := newTabWriter()
			for _, it := range resp.Items {
				p := it.Path
				if it.IsDir {
					p += "/"
				}
				fmt.Fprintf(tw, "%s\t%s\n", p, it.ID)
			}
			_ = tw.Flush()
			return
		}

	case "mkdir", "mv", "rename", "rm", "organize undo", "organize apply":
		var resp struct {
			DryRun    bool        `json:"dry_run"`
			JournalID string      `json:"journal_id"`
			Report    ApplyReport `json:"report"`
			Projected *struct {
				ConflictCount int `json:"conflict_count"`
			} `json:"projected"`
			Publish map[string]any `json:"publish"`
		}
		if json.Unmarshal(data, &resp) == nil && len(resp.Report.Results) > 0 {
			tw := newTabWriter()
			for _, r := range resp.Report.Results {
				msg := firstNonEmpty(r.Error, r.Detail)
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.Status, r.ID, r.Op, msg)
			}
			_ = tw.Flush()
			if resp.Projected != nil && resp.Projected.ConflictCount > 0 {
				fmt.Printf("\nconflicts: %d\n", resp.Projected.ConflictCount)
			}
			if resp.JournalID != "" {
				fmt.Printf("\njournal: %s  (undo: litepan organize undo %s --commit)\n", resp.JournalID, resp.JournalID)
			}
			if resp.Publish != nil {
				if skipped, _ := resp.Publish["skipped"].(bool); skipped {
					fmt.Printf("publish: skipped (%s)\n", asStr(resp.Publish["reason"]))
				} else if jid := asStr(resp.Publish["job_id"]); jid != "" {
					fmt.Printf("publish: job %s\n", jid)
				} else if errMsg := asStr(resp.Publish["error"]); errMsg != "" {
					fmt.Printf("publish: failed (%s)\n", errMsg)
				}
			}
			return
		}

	case "task publish", "task pipeline":
		var resp struct {
			JobID    string        `json:"job_id"`
			Detached bool          `json:"detached"`
			Steps    []publishStep `json:"steps"`
			Failed   int           `json:"failed"`
		}
		if json.Unmarshal(data, &resp) == nil && (len(resp.Steps) > 0 || resp.JobID != "") {
			tw := newTabWriter()
			for _, st := range resp.Steps {
				fmt.Fprintf(tw, "%s\t%s\t%s\n", st.Status, st.Step, st.Detail)
			}
			_ = tw.Flush()
			if resp.JobID != "" {
				if resp.Detached {
					fmt.Printf("\njob: %s (detached; inspect via 'litepan task job %s')\n", resp.JobID, resp.JobID)
				} else {
					fmt.Printf("\njob: %s  failed: %d\n", resp.JobID, resp.Failed)
				}
			}
			return
		}

	case "scan":
		var resp struct {
			Library   string `json:"library"`
			ShowCount int    `json:"show_count"`
			Shows     []struct {
				Path        string `json:"path"`
				Title       string `json:"title"`
				Year        *int   `json:"year"`
				TMDBID      *int   `json:"tmdb_id"`
				Tagged      bool   `json:"tagged"`
				SeasonCount int    `json:"season_count"`
				VideoCount  int    `json:"video_count"`
			} `json:"shows"`
		}
		if json.Unmarshal(data, &resp) == nil {
			fmt.Printf("library: %s  shows: %d\n", resp.Library, resp.ShowCount)
			tw := newTabWriter()
			for _, sh := range resp.Shows {
				tag := "untagged"
				if sh.TMDBID != nil {
					tag = fmt.Sprintf("tmdb-%d", *sh.TMDBID)
				}
				yr := "-"
				if sh.Year != nil {
					yr = strconv.Itoa(*sh.Year)
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%d seasons\t%d videos\t%s\n", tag, sh.Title, yr, sh.SeasonCount, sh.VideoCount, sh.Path)
			}
			_ = tw.Flush()
			return
		}

	case "doctor":
		var resp struct {
			Libraries  []string      `json:"libraries"`
			IssueCount int           `json:"issue_count"`
			Issues     []DoctorIssue `json:"issues"`
		}
		if json.Unmarshal(data, &resp) == nil {
			fmt.Printf("libraries: %d  issues: %d\n", len(resp.Libraries), resp.IssueCount)
			if len(resp.Issues) > 0 {
				tw := newTabWriter()
				for _, iss := range resp.Issues {
					fmt.Fprintf(tw, "%s\t%s\t%s\n", iss.Severity, iss.Kind, iss.Message)
				}
				_ = tw.Flush()
			}
			return
		}

	case "intake":
		var resp struct {
			Staging      string `json:"staging"`
			Total        int    `json:"total"`
			NeedsTMDB    int    `json:"needs_tmdb"`
			UnlikelyTMDB int    `json:"unlikely_tmdb"`
			Groups       []struct {
				GroupKey        string   `json:"group_key"`
				ItemCount       int      `json:"item_count"`
				QueryCandidates []string `json:"query_candidates"`
				Flags           []string `json:"flags"`
				EpisodeRange    []int    `json:"episode_range"`
			} `json:"groups"`
		}
		if json.Unmarshal(data, &resp) == nil {
			fmt.Printf("staging: %s  total: %d  needs_tmdb: %d  skipped: %d\n", resp.Staging, resp.Total, resp.NeedsTMDB, resp.UnlikelyTMDB)
			tw := newTabWriter()
			for _, g := range resp.Groups {
				ep := "-"
				if len(g.EpisodeRange) == 2 {
					ep = fmt.Sprintf("E%02d-E%02d", g.EpisodeRange[0], g.EpisodeRange[1])
				}
				q := strings.Join(g.QueryCandidates, " | ")
				f := strings.Join(g.Flags, ",")
				fmt.Fprintf(tw, "%s\t%d items\t%s\t%s\t%s\n", g.GroupKey, g.ItemCount, ep, q, f)
			}
			_ = tw.Flush()
			return
		}

	case "explain":
		var m map[string]any
		if json.Unmarshal(data, &m) == nil {
			tw := newTabWriter()
			fmt.Fprintf(tw, "original\t%s\n", asStr(m["original_name"]))
			fmt.Fprintf(tw, "cleaned\t%s\n", asStr(m["cleaned"]))
			fmt.Fprintf(tw, "confidence\t%s\n", asStr(m["confidence"]))
			fmt.Fprintf(tw, "queries\t%s\n", strings.Join(toStringSlice(m["query_candidates"]), " | "))
			if fb := toStringSlice(m["raw_fallbacks"]); len(fb) > 0 {
				fmt.Fprintf(tw, "fallbacks\t%s\n", strings.Join(fb, " | "))
			}
			_ = tw.Flush()
			return
		}

	case "tmdb search":
		var resp struct {
			Query   string          `json:"query"`
			Results []tmdbCandidate `json:"results"`
		}
		if json.Unmarshal(data, &resp) == nil {
			tw := newTabWriter()
			for _, c := range resp.Results {
				yr := "-"
				if c.Year != nil {
					yr = strconv.Itoa(*c.Year)
				}
				fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s\n", c.MediaType, c.TMDBID, yr, c.Title, c.OriginalTitle)
			}
			_ = tw.Flush()
			return
		}

	case "source list":
		var resp struct {
			Sources []struct {
				Name       string   `json:"name"`
				Kind       string   `json:"kind"`
				Enabled    bool     `json:"enabled"`
				Categories []string `json:"categories"`
				Target     string   `json:"target"`
			} `json:"sources"`
		}
		if json.Unmarshal(data, &resp) == nil {
			tw := newTabWriter()
			for _, sp := range resp.Sources {
				state := "disabled"
				if sp.Enabled {
					state = "enabled"
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", sp.Name, sp.Kind, state, strings.Join(sp.Categories, ","), sp.Target)
			}
			_ = tw.Flush()
			return
		}

	case "source search":
		var resp struct {
			Results []Release `json:"results"`
		}
		if json.Unmarshal(data, &resp) == nil {
			tw := newTabWriter()
			for _, rel := range resp.Results {
				sd := "-"
				if rel.Seeders != nil {
					sd = strconv.Itoa(*rel.Seeders)
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", sd, firstNonEmpty(rel.Size, "-"), firstNonEmpty(rel.Subtitles, "-"), firstNonEmpty(rel.Resolution, "-"), rel.Provider, rel.Title)
			}
			_ = tw.Flush()
			return
		}

	case "sub list":
		var resp struct {
			Subscriptions []AnimeSubscription `json:"subscriptions"`
		}
		if json.Unmarshal(data, &resp) == nil {
			tw := newTabWriter()
			for _, sub := range resp.Subscriptions {
				season := "-"
				if sub.Season != nil {
					season = fmt.Sprintf("S%02d", *sub.Season)
				}
				fmt.Fprintf(tw, "%s\t%s\ttmdb-%d\t%s\tep=%d\t%s\n", sub.ID, sub.Title, sub.TMDBID, season, sub.LastDownloadedEp, sub.TargetDir)
			}
			_ = tw.Flush()
			return
		}

	case "sub run":
		var resp struct {
			Commit  bool `json:"commit"`
			Results []struct {
				ID    string `json:"id"`
				Title string `json:"title"`
				Error string `json:"error"`
				Items []struct {
					Status     string `json:"status"`
					Episode    int    `json:"episode"`
					Title      string `json:"title"`
					TargetName string `json:"target_name"`
					Reason     string `json:"reason"`
					Error      string `json:"error"`
				} `json:"items"`
			} `json:"results"`
		}
		if json.Unmarshal(data, &resp) == nil {
			tw := newTabWriter()
			for _, sr := range resp.Results {
				if sr.Error != "" {
					fmt.Fprintf(tw, "error\t%s\t%s\n", sr.ID, sr.Error)
					continue
				}
				for _, it := range sr.Items {
					detail := firstNonEmpty(it.Error, it.Reason, it.TargetName, it.Title)
					fmt.Fprintf(tw, "%s\t%s\tE%02d\t%s\n", it.Status, sr.ID, it.Episode, detail)
				}
			}
			_ = tw.Flush()
			return
		}

	case "skill list":
		var resp struct {
			References []skillRefInfo `json:"references"`
		}
		if json.Unmarshal(data, &resp) == nil {
			tw := newTabWriter()
			for _, r := range resp.References {
				state := "present"
				if !r.Exists {
					state = "missing"
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.Name, r.Source, state, r.Summary)
			}
			_ = tw.Flush()
			return
		}

	case "skill status":
		var resp struct {
			Canonical     string `json:"canonical"`
			Installations []struct {
				Path   string `json:"path"`
				Kind   string `json:"kind"`
				State  string `json:"state"`
				Detail string `json:"detail"`
			} `json:"installations"`
		}
		if json.Unmarshal(data, &resp) == nil {
			if len(resp.Installations) == 0 {
				fmt.Println("no installations found")
				return
			}
			tw := newTabWriter()
			for _, inst := range resp.Installations {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", inst.State, inst.Kind, inst.Path, inst.Detail)
			}
			_ = tw.Flush()
			return
		}

	case "gateway queue":
		var resp struct {
			Items []GatewayQueueItem `json:"items"`
		}
		if json.Unmarshal(data, &resp) == nil {
			if len(resp.Items) == 0 {
				fmt.Println("queue is empty")
				return
			}
			tw := newTabWriter()
			for _, it := range resp.Items {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", it.ID, it.Status, it.Who, it.Created, it.Text)
			}
			_ = tw.Flush()
			return
		}

	case "gateway jobs":
		var resp struct {
			Jobs []GatewayJob `json:"jobs"`
		}
		if json.Unmarshal(data, &resp) == nil {
			if len(resp.Jobs) == 0 {
				fmt.Println("no gateway jobs")
				return
			}
			tw := newTabWriter()
			for _, j := range resp.Jobs {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", j.ID, j.Status, j.Started, strings.Join(j.Args, " "))
			}
			_ = tw.Flush()
			return
		}

	case "portal user list":
		var resp struct {
			Users []string `json:"users"`
		}
		if json.Unmarshal(data, &resp) == nil {
			for _, u := range resp.Users {
				fmt.Println(u)
			}
			return
		}

	case "portal user add":
		var resp struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if json.Unmarshal(data, &resp) == nil && resp.Username != "" {
			fmt.Printf("%s / %s\n", resp.Username, resp.Password)
			return
		}

	case "config":
		var m map[string]any
		if json.Unmarshal(data, &m) == nil {
			keys := make([]string, 0, len(m))
			for k := range m {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			tw := newTabWriter()
			for _, k := range keys {
				fmt.Fprintf(tw, "%s\t%v\n", k, m[k])
			}
			_ = tw.Flush()
			return
		}
	}

	var pretty any
	if json.Unmarshal(data, &pretty) == nil {
		if b, err := json.MarshalIndent(pretty, "", "  "); err == nil {
			fmt.Println(string(b))
			return
		}
	}
	fmt.Println(string(data))
}
