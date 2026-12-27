# Organizing Media: Triage, Identity, and Plans

Read before authoring an organize plan. Covers `intake` / `explain`, TMDB disambiguation traps, multi-version and subtitle naming, plan JSON schema, and `doctor` issue kinds.

## Triage (`intake` and `explain`)

Staging directories have the noisiest filenames. `intake` does not guess titles—it strips known noise, groups related files, pairs videos with subtitles, unwraps 115 wrapper directories, and emits search candidates:

```bash
litepan intake /Incoming --json
litepan intake "/Incoming/Old Series Pack" --json
```

Key output fields per group: `query_candidates` (CJK and Latin split cleanly), `noise_stripped`, `episodes_present`, `episode_gaps`, `pairs` (video <-> companion subtitles), `flags`, and `source_path`.

- `unlikely_tmdb`: OS ISOs, archives, torrents, studio codes—skip TMDB lookup (hidden by default; pass `--show-skipped` to inspect).
- `title_uncertain`: aggressive noise stripping; drill down with `explain`.
- `wrapper_dir`: 115 offline downloads often wrap a file inside a directory with the same name (`X.mkv/X.mkv`). `intake` penetrates by default (`--descend`) and sets `source_path` to the inner file.

Noise stripping is lossy (e.g. bracketed titles). When search candidates miss, inspect the raw name and strip trace:

```bash
litepan explain "/Incoming/file.mkv" --json
litepan explain "Raw Filename.mkv" --name --json
```

## Identity (`tmdb`)

TMDB commands reuse LitePan's server-side TMDB key and proxy settings (`mo_tmdb_*`, or set via `litepan tmdb login` on the host):

```bash
litepan tmdb search "Title" --translations --json   # Narrow with --type tv|movie, --year YYYY
litepan tmdb show <id> --type tv --json             # Season layout, translations, genres, adult flag
litepan tmdb season <id> <N> --json                 # Episode list for season N
litepan tmdb name <id> --season N --json            # Canonical show_dir, season_dir, episode filenames
```

### Three Traps

1. **Movie / TV ID collisions.** Example: `tmdb-71376` is both a 1995 movie and a 2012 TV series. Matching `{tmdb-xxx}` digits alone never proves two directories are the same work.
2. **TMDB season numbering differs from fansub numbering.** Some shows put all episodes in `Season 01` on TMDB (e.g. `S01E25` is season 2 ep 1—do NOT move it to `Season 02`). Others split seasons on TMDB while fansubs use absolute numbering (`S02E26` needs offset subtraction). Always verify against `tmdb show`.
3. **Intentional multi-version episodes** (TV + BD, or two release groups):
   ```text
   Show (2020) S01E25.mkv             <- at most one unlabeled primary file
   Show (2020) S01E25 - Shroud.mkv    <- every additional version carries " - Label"
   ```
   Never leave two unlabeled files for the same episode.

### Subtitles

Subtitle filename = matching video stem + optional language tag + subtitle extension:
```text
Show (2020) S01E48.sc.ass
Show (2020) S01E48 - Purple.sc.ass
```
Always relocate and rename companion subtitles together with their video. For standalone subtitle uploads, use `litepan upload add --name`.

## Plan Schema

```json
{
  "version": 1,
  "actions": [
    { "id": "mk", "op": "mkdir", "path": "/Library/Show (2019) {tmdb-88803}/Season 02" },
    {
      "id": "ep03",
      "op": "relocate",
      "src_path": "/Incoming/[Group] Show S2 - 03 [1080p].mkv",
      "dst_dir": "/Library/Show (2019) {tmdb-88803}/Season 02",
      "to": "Show (2019) S02E03.mkv",
      "depends_on": ["mk"],
      "reason": "Move S02E03 into canonical season folder"
    }
  ]
}
```

| `op` | Purpose | Required fields |
|---|---|---|
| `mkdir` | Create directory recursively | `path` |
| `relocate` | Rename in place first, then move | `src_path` or `src_id`, plus at least one of `dst_dir` / `to` |
| `move` | Move only | source + `dst_dir` |
| `rename` | Rename only | source + `to` |
| `trash` | Send to 115 recycle bin | source |
| `rmdir_empty` | Remove empty dir (refuses if non-empty) | `path` |

- Prefer `src_path` over `src_id` because 115 can reassign `file_id` after moves.
- `depends_on` is topologically sorted and cycle-checked; downstream steps skip automatically if an upstream dependency fails.
- Leaving both `dst_dir` and `to` empty marks an action as unfilled (`--commit` rejects unfilled actions).

```bash
litepan organize plan <source> -o plan.json         # Generate skeleton plan
litepan organize validate plan.json --json          # Static validation
litepan organize apply plan.json --json             # Dry-run + projected.conflicts
litepan organize apply plan.json --commit --publish --detach --json
litepan organize history --json                     # List journals (alias: organize journal)
litepan organize undo [journal_id] --commit --json  # Roll back latest or specified journal
```

Do not commit when `projected.conflicts` is non-empty (`collision`, `occupied`, `missing_target_dir`, `rmdir_not_empty`).

## `doctor` Issue Kinds

```bash
litepan doctor /Library --verify-tmdb --json        # Filter with --severity error|warn|info
```

| `kind` | Severity | Meaning & action |
|---|---|---|
| `tmdb_type_collision` | error | Movie/TV namespace collision—never merge |
| `split_show` | error | Verified duplicate directories for the same work—consolidate |
| `ambiguous_duplicate` | error | Multiple unlabeled files for one episode |
| `suspected_split` | warn | Duplicate `{tmdb-xxx}` in one library—run `--verify-tmdb` first |
| `missing_tmdb_tag` | warn | Missing `{tmdb-xxx}` folder tag |
| `loose_episodes` | warn | Videos sitting at show root alongside `Season` dirs |
| `loose_file_in_library` | warn | Video sitting directly at library root |
| `empty_show` | warn | Empty leftover show directory |
| `multi_version` | info | Properly labeled multi-version episode |
| `cross_library_duplicate` | info | Present in multiple libraries (normal for airing + archive) |

Ignore non-media directories (BDMV packs, font backups) with `litepan config --add-ignore <pattern>`.
