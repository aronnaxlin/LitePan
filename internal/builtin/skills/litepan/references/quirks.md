# 115 and LitePan Quirks

Read when a command fails, runs slowly, or produces unexpected results.

## 115 Cloud Drive

- **Writes are asynchronous and eventually consistent.** API success does not mean immediate visibility. The CLI polls after `mkdir`, `rename`, `mv`, and `rm`, so each action can take a few seconds.
- **Moves may reassign `file_id`.** Old IDs can become stale references that return error `20018` when read. Prefer `src_path` in plans.
- **Offline downloads wrap files in same-named folders** (`Movie.mkv/Movie.mkv`). `intake` penetrates these by default and sets `source_path` to the inner file.
- **Do not move LitePan-managed folders in the 115 web UI.** Partial moves can corrupt cached folder trees and break cache/STRM scans.
- **Refreshing huge library roots can time out.** Avoid `ls --refresh` on roots with hundreds of entries; use cached listings or browse one level deeper.

## Error Codes

| Error | Meaning | Recovery |
|---|---|---|
| `20018` | File not found or deleted | Often a stale/broken directory; locate with `doctor`, clean up, and refresh cache |
| `990003` | Failed to remove empty source dir | Usually harmless; remove manually if persistent |
| `20130827` / rate limit | 115 throttling | Increase `api_interval` on cache/STRM tasks and retry |
| Cache mutex error | Same-account cache-retention or organize task is running | Wait for the active task to finish before running STRM |

Run `litepan task health --json` to aggregate errors across organize, cache-retention, and STRM tasks with remediation hints.

## LitePan Server

- **Global scrape lock**: Only one metadata scrape runs at a time; check `litepan strm scrape progress`.
- **Stale scrape index**: Deleting directories in 115 does not auto-prune the scrape index; run `litepan strm scrape reindex --task <id>`.
- **Cache-retention throttle**: Manual `cache refresh` is throttled by the account cache TTL (typically 30 minutes) and returns `too_soon: true` with `retry_after_seconds`.
- **Single-library Emby refresh**: LitePan v1.0.0 requires `mode=library` with `library_id`; the CLI sets this automatically when `--library` is provided.
