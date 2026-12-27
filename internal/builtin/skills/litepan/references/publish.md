# Publishing: STRM, Metadata Scrape, and Emby

Read when making newly organized files visible in Emby. Covers targeted `task publish`, path-to-Emby library bindings, background `--detach` jobs, whole-library `task pipeline`, and step commands.

## Preferred: Targeted Publish (`task publish`)

Processes only the affected destinations instead of rescanning and re-scraping entire libraries:

```bash
litepan task publish <path>... --json
litepan task publish <path>... --detach --json
litepan task publish <path>... --emby-library <id> --json
litepan task job <job_id> --json                    # Check background job status
```

`organize apply --commit --publish [--detach]` and `sub run --commit --publish [--detach]` call this directly in-process.

Execution flow:
1. **STRM**: descends up to 3 levels under each destination to find directories directly containing files and calls LitePan's `GenerateCurrentDirectory` with segment arrays (`currentDirs`). For in-library file moves, also refreshes the source parent directory to remove stale `.strm` files. For whole-directory moves/renames inside a library, falls back to a whole-task STRM scan (skipping 30-minute `cache-retention` throttling when v1.0.0 115 tree enhanced scan is enabled).
2. **Metadata scrape**: rebuilds the task index and locates the exact work(s) matching the destinations. Existing works with `.nfo` run single-work `Rescrape`; brand-new works carrying `{tmdb-xxx}` without `.nfo` run single-work `Rematch` directly—avoiding whole-library re-scrapes of ongoing series. Falls back to whole-task scrape only when a work cannot be matched.
3. **Emby refresh**: refreshes the `--emby-library` if provided, else auto-matches the deepest path binding stored via `task bindings`, else refreshes all libraries. Always passes `mode=library` when targeting a specific library ID (required by LitePan v1.0.0).

Use `--detach` when ingesting a full season or when the caller has a short execution timeout: STRM generation finishes synchronously, while scraping and Emby refresh continue inside a tracked server goroutine persisted in `cli_publish_jobs`. Inspect via `litepan task job <job_id>` or `litepan task jobs`.

### Auto-selecting Emby Libraries (`task bindings`)

Bind each library path once so `task publish` targets the right Emby library automatically:

```bash
litepan task bindings set /Animate <emby_library_id> [--config-id <emby_config_id>]
litepan task bindings list --json
litepan task bindings rm /Animate
```

## Fallback: Whole-Library Pipeline (`task pipeline`)

Runs cache refresh -> full STRM scan -> full scrape -> Emby refresh for a task:

```bash
litepan task pipeline --strm-task <id> --cache-config <id> --emby-library <id> --json
```

Supports `--skip-scrape` and `--skip-emby`.

## Step Commands

```bash
litepan strm list --json
litepan strm run <id> [--mode auto|full|branch] --wait --json
litepan strm dir-status <dir> --json                # matched_task_id=0 means outside any STRM task
litepan strm generate-here <dir> --json             # Single directory only (non-recursive)

litepan strm scrape run --task <id> --wait --json
litepan strm scrape progress --json
litepan strm scrape items --task <id> -k <keyword> --json
litepan strm scrape rescrape <item_id> --task <id> --json
litepan strm scrape rematch <item_id> --tmdb <id> --type tv --task <id> --json
litepan strm scrape mark-normal <item_id> --task <id> --json
litepan strm scrape reindex --task <id> --json

litepan cache list | refresh <id> | stop <id> | stats | clear --yes
litepan emby libraries [--config-id <id>] --json
litepan emby refresh --library <id> [--config-id <id>] --json
```

## Troubleshooting

- **STRM mutex error**: STRM scans cannot run concurrently with a cache-retention or media-organize task on the same account. Wait for it to finish and retry.
- **Scrape busy**: Only one global scrape operation runs at a time; check `litepan strm scrape progress`.
- **Wrong match**: Locate the item with `strm scrape items --task <id> -k <keyword>`, then run `strm scrape rematch`.
- **Deleted folder still in scrape list**: Run `litepan strm scrape reindex --task <id>`.
- **Not showing up in Emby**: Verify `.strm` exists (`strm dir-status`), check `task job` / `strm scrape progress`, then trigger `emby refresh`.
