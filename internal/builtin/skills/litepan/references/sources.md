# Acquiring Media: Sources, 115 Shares, and Offline Downloads

Read when searching for releases, saving 115 share links, or submitting offline downloads.

## Unified Search (`source`)

Queries all enabled source plugins concurrently, normalizes release facts, and deduplicates by `info_hash`:

```bash
litepan source search "Bocchi the Rock" --category anime --json
litepan source list --json
litepan source health --json
litepan source enable|disable <name>
litepan source set <name> key=value [--unset key]
```

- `--category`: `anime`, `tv`, `movie`, or `adult` (omit for all).
- Output: `{success, query, category, page, results, providers, notes?}`. Exits `1` only when every matched provider fails; inspect `providers[].ok`, `providers[].error`, and `warnings` for partial failures.
- Normalized `results[]` fields: `provider`, `sub_source`, `title`, `magnet`, `url`, `info_hash`, `size_bytes`, `size`, `seeders`, `leechers`, `published_at`, `is_season_pack`, `group`, `resolution`, `source` (`BD`/`WEB`/`DVD`/`TV`), `subtitles`, `video_codec`. Pass `--raw` to include raw provider items.
- `seeders: null` means the upstream source does not report seeder counts (not zero).
- Empty `subtitles` means no subtitle signal was found in the title; it does not prove subtitles are absent. Prefer `anime_garden` for Chinese fansubs.
- For completed series, prefer releases with `is_season_pack: true`.

### External Source Plugins

Built-in plugin: `anime_fetcher` (Nyaa, AnimeGarden; Sukebei for `adult`).
Additional plugins can be registered via the executable or HTTP plugin protocol (stored in LitePan's `cli_kv`):

```bash
litepan source register <name> --kind exec --target /path/to/plugin --categories movie,tv
litepan source register <name> --kind http --target https://plugin.example.com --categories movie,tv
litepan source unregister <name>
```

- **Executable protocol**: invoked as `<target> health` or `<target> search` with JSON on stdin (`{query, category, sort_by, page, options}`) and JSON on stdout (`{ok, detail}` or `{results: [...], warnings: [...]}`).
- **HTTP protocol**: `GET <target>/health` and `GET <target>/search?q=...&category=...&page=...`.

## Raw Fetcher Search (`anime`)

Use when you need raw fetcher facets, grouping, or AniList/Bangumi title resolution:

```bash
litepan anime search "Frieren" --source nyaa --sort-by quality --json
litepan anime search "Frieren" --filter resolution=1080p --filter source=bd-remux --json
litepan anime resolve "Frieren" --json
litepan anime health --json
```

- `--sort-by`: `relevance` (default), `quality`, `date`, `seeders`.
- `--filter` keys: `titleKey`, `fansub`, `language`, `subtitles`, `resolution`, `source`, `videoCodec`, `audio`, `uploader` (`video_codec` and `title_key` aliases accepted).
- Base URL defaults to `https://fetcher.server.aronnax.site`; override via `source set anime_fetcher base=...`, `config --set-fetcher`, or `LITEPAN_FETCHER_BASE`.

## 115 Share Links (`share`)

Runs directly through the LitePan server (all 115 requests stay on the server host). Pass full pasted share text via stdin (`-`) to keep codes out of shell history and process args. Supports `115.com`, `115cdn.com`, `115pan.com`, `115vod.com`, `anxia.com`, `share.115.com`, and `#share_code-password#`. One share per call; override password with `--password`. Never pass a 115 share URL to `offline add`.

```bash
litepan share ls - --json < share.txt
litepan share ls - --cid <dir_id> --json < share.txt
litepan share save - --to /Incoming --json < share.txt          # Dry-run
litepan share save - --to /Incoming --commit --json < share.txt # Transfer
```

Actual transfer (`--commit`) requires a 115 web Cookie for the same UID as the 115 Open account, configured once on the server host via pipe:

```bash
printf '%s' "$COOKIE" | litepan share login --account 1
litepan share logout --account 1
```

After `--commit`, confirm files with `litepan ls /Incoming --refresh --json`. On timeout, inspect the destination before retrying (`share save` cannot be undone).

## Offline Downloads (`offline`)

```bash
litepan offline caps --json
litepan offline add "<magnet>" --dest /Incoming/Show --json          # Returns task_ids
litepan offline add "<magnet>" --dest /Incoming/Show --wait --json   # Wait up to --timeout (default 1800s)
litepan offline wait <task_id>... --json
litepan offline list --refresh --json
litepan offline rm <task_id>... --json
```

- Tracks only the tasks submitted in the call (matched by hex/base32 `info_hash` or exact URL); unmatched links appear in `unmatched`.
- With `--wait`, failure or timeout exits `1` with `success: false`.
- Completed downloads may be wrapped in a same-named directory (`X.mkv/X.mkv`); pass the staging folder to `intake`.
