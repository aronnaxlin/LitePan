# Seasonal Anime Subscriptions (`sub`)

Read when setting up or running Mikan RSS anime tracking. Subscriptions are stored inside LitePan's SQLite database (`cli_kv`).

## Managing Subscriptions

Always verify season numbering and episode start via `litepan tmdb show <id> --type tv --json` before adding a subscription:

```bash
litepan sub add <sub_id> --title "Title" --tmdb <tmdb_id> --rss "<mikan_rss>" \
  --season N [--episode-offset K] [--filter "1080p"] [--dest /Airing] [--subgroup Group] [--year YYYY]
litepan sub list --json
litepan sub remove <sub_id>
```

- `--season` is required for automatic download; subscriptions without `--season` report `needs_review` during `sub run`.
- `--episode-offset`: subtracted from the parsed filename episode number to obtain the TMDB episode number (e.g. set `12` when a fansub releases S02E01 as episode `13`).
- `--filter`: case-insensitive title substring filter.
- `--dest`: defaults to `/新番`. Reuses an existing `{tmdb-<id>}` directory under `--dest` when present, or creates a canonical show folder.

## Checking and Running

```bash
litepan sub check [sub_id] [--proxy http://...] --json
litepan sub run [sub_id] --json                                   # Dry-run planned targets
litepan sub run [sub_id] --commit --publish --detach --json       # Download -> organize -> publish
```

For each new item on `--commit`, `sub run`:
1. Submits an offline download into `/云下载/<title>` and waits for completion.
2. Unwraps single-video wrapper directories and pairs companion subtitles.
3. Moves and renames the video and subtitles into `Season NN` using the transactional executor (writing an undoable journal to `cli_journals`).
4. Records the downloaded `info_hash` and episode number.
5. With `--publish`, triggers targeted `task publish` (or background `--detach`).

Per-item `status` values:
- `planned`: dry-run preview.
- `done`: organized and recorded (`orphans` lists untouched extra files).
- `needs_review`: inspect `reason` (missing season, unparseable episode, episode < 1 after offset, or != 1 video file); resolve manually with `intake` and `organize`.
- `failed`: offline download or organize failed (check `journal_id` if rollback is needed).

Record manually handled episodes to prevent redownloading:

```bash
litepan sub record <sub_id> --hash <info_hash> --ep <episode>
```
