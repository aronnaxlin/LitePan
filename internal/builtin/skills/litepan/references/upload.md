# Local File Uploads (`upload`)

Read when uploading local files, folders, or companion subtitles into 115.

`upload add` defaults to dry-run and lists planned destinations, missing directories, and name collisions:

```bash
litepan upload add ./folder --dest /Incoming -r --json
litepan upload add ./folder --dest /Incoming -r --commit --json
litepan upload add ./ep03.ass --dest "/Library/Show (2023) {tmdb-1}/Season 01" \
  --name "Show (2023) S01E03.sc.ass" --commit --json
```

- Directory upload follows `cp -r` semantics (`upload add foo --dest /X -r` lands at `/X/foo/...`); pass `--flat` to flatten into `--dest`.
- `--on-conflict overwrite|skip|rename` (default `overwrite`). `rename` chooses a free `name (N).ext` client-side before streaming.
- `--include` and `--exclude` accept globs (repeatable). System junk (`.DS_Store`, `__MACOSX`, `._*`, `.trash-*`) is skipped by default unless `--keep-junk` is set.
- Use `--name` when adding subtitles directly to a season folder, then run `litepan task publish <season_dir>`.

## Two-Stage Upload Behavior

1. **Stream to LitePan (`/api/cli/upload`)**: streams files via `io.Pipe` over the local Unix socket (or remote HTTPS with admin session) into LitePan's temp directory.
2. **Push from LitePan to 115**: background queue visible via `upload list`.

`upload add --commit` waits until tasks finish and automatically retries failed pushes with `upload resume` (default `--retry 2`). Pass `--no-wait` to return immediately after queueing.

Because failed pushes keep their temporary file on the server, resume instead of re-uploading:

```bash
litepan upload list --active --json
litepan upload list --status failed --json
litepan upload resume <task_id>...
litepan upload pause <task_id>...
litepan upload rm <task_id>... [--delete-file]
litepan upload clean --json                         # Removes finished task records & frees temp files
litepan upload concurrency [1-5]
```
