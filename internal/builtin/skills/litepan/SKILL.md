---
name: litepan
description: Operate a 115 cloud media library via the built-in litepan CLI—find and download releases, transfer 115 shares, triage incoming files, resolve TMDB identity, organize and undo changes, generate STRM and metadata, refresh Emby, manage RSS anime subscriptions, and upload local files. Use whenever a user asks to intake, organize, rename, fix library structure, scrape, refresh Emby, manage 115 cloud files, offline-download magnets, transfer 115 share links, subscribe to airing anime, or upload local files. The CLI observes and executes deterministically; the AI decides.
---

# LitePan Built-In CLI

`litepan` exposes 115 cloud directories as structured facts and executes explicit plans faithfully. Semantic judgment (which work this is, which library it belongs to, which season/episode it maps to) belongs to the AI—never let the CLI guess titles.

## Core Rules

1. **Dry-run first, `--commit` second.** Every mutating command (`organize apply`, `mv`, `rename`, `mkdir`, `rm`, `upload add`, `share save`, `sub run`) defaults to dry-run. Committed file moves/renames/mkdirs write a journal in LitePan (`cli_journals`) and can be rolled back with `litepan organize undo --commit` (`rm` goes to the 115 recycle bin; `share save` is irreversible).
2. **Merge by TMDB ID, never by title.** A single title often appears under romaji, Simplified Chinese, and Traditional Chinese spellings. Resolve each to a TMDB ID first.
3. **TMDB `movie` and `tv` are separate ID namespaces.** The same numeric ID can refer to two unrelated works. Always run `litepan doctor --verify-tmdb --json` before merging suspected splits.
4. **Ask the user when uncertain.** For files without episode numbers, ambiguous library placement, or low-confidence intake items, show the candidates and ask rather than guessing.
5. **Machine-specific paths and IDs stay local.** Read `litepan --skill local-env` (or check `litepan task bindings list`, `litepan strm list`, `litepan emby libraries`) instead of hardcoding machine paths.

## Workflows

| Situation | Workflow | Reference |
|---|---|---|
| Missing media to acquire | `source search` -> pick release -> `offline add --dest <staging>` -> `intake` | `sources` |
| Received a 115 share link/text | Run on server host: `share ls -` -> `share save - --to <staging>` -> `--commit` | `sources` |
| New files in staging dir | `intake` -> `tmdb` identity -> `organize plan/apply` -> `--publish` | `organize` |
| Library structure issues | `doctor --verify-tmdb` / `scan` -> `organize` fix -> `--publish` | `organize` |
| Seasonal anime tracking | `sub add` -> `sub run --commit --publish --detach` | `subscription` |
| Upload local files/subtitles | `upload add` (dry-run then `--commit`) -> `intake` or `task publish` | `upload` |
| Publish organized files to Emby | `organize apply --commit --publish [--detach]` or `task publish <path>` | `publish` |
| Errors, slow ops, stuck tasks | Check `quirks`, then `publish` troubleshooting | `quirks` |

## Common Commands

```bash
litepan intake /Incoming --json                       # Strip noise, group releases, emit query candidates & pairs
litepan tmdb search "Title" --translations --json     # All candidates with multilingual titles
litepan tmdb show <id> --type tv --json               # Season structure, genres, adult flag, translations
litepan tmdb name <id> --season N --json              # Canonical show dir & episode filenames

litepan organize plan <source> -o plan.json           # Skeleton plan; fill dst_dir / to
litepan organize validate plan.json --json            # Validate schema, deps, cycles, unfilled items
litepan organize apply plan.json --json               # Dry-run with projected.conflicts
litepan organize apply plan.json --commit --publish --detach

litepan ls|tree|find <path> --json                    # Browse; ls --parse adds episode signals
litepan mv|rename|mkdir|rm ... --commit               # Single-step ops (dry-run by default)
litepan organize history|undo [id] --commit           # Audit & rollback journals
```

## Naming Convention

```text
/<Library>/Title (2023) {tmdb-209867}/Season 01/Title (2023) S01E12.mkv
/<Library>/Movie Title (2020) {tmdb-532323}/Movie Title (2020).mkv
```

- Show directory: `Title (Year) {tmdb-ID}`. Movies do not use `Season` folders.
- Episodes: `Title (Year) SxxExx.ext`; specials go in `Season 00`.
- Subtitles must share the exact video stem plus language/format suffix (e.g. `... S01E12.sc.ass`). See `organize` for multi-version tags.

## CLI Conventions

- Global flags (`--json`, `--quiet`/`-q`, `--account <id>`, `--host <https://...>`) may appear anywhere before `--`.
- With `--json`, stdout contains a single JSON document; progress notes go to stderr.
- Exit codes: `0` success, `1` failure / conflicts / error-level doctor issues.
- On the LitePan host, commands connect automatically over the private Unix socket (`<dataDir>/.cli/litepan.sock`) with no extra login. Over remote HTTPS, use `--host` + `litepan login` (or `LITEPAN_COOKIE`).

## References

Read references on demand via `litepan --skill <name>` (or `litepan skill list`):

| Name | When to read |
|---|---|
| `local-env` | Host-specific library paths, staging dir, STRM/cache/Emby IDs (machine-local file) |
| `organize` | Before writing plans: `intake`, plan schema, TMDB season/collision traps, multi-version, `doctor` kinds |
| `publish` | Targeted `task publish`, `task bindings`, `task job`, `task pipeline`, STRM, scrape, Emby |
| `sources` | Finding media & downloading: `source` plugins, `anime`, `share`, `offline` |
| `subscription` | Mikan RSS anime tracking (`sub`) |
| `upload` | Streaming local uploads, conflict policies, resuming failed pushes, adding subtitles |
| `gateway` | Built-in Cloudflare-ready HTTP `/run` gateway, request queue, and friend `/portal` |
| `quirks` | 115 & LitePan operational behaviors, error codes, ID changes, wrapper dirs |
