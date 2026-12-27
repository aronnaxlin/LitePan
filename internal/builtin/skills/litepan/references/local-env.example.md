# Local Environment Template

Copy this structure into `~/.config/litepan-cli/local-env.md` (or `$LITEPAN_CONFIG_DIR/local-env.md`) on each host. Read it via `litepan --skill local-env`. This file is machine-specific and never bundled into the binary.

Populate IDs dynamically with `litepan strm list`, `litepan cache list`, and `litepan emby libraries`, and optionally register automatic Emby routing via `litepan task bindings set <path> <emby_library_id>`.

## Libraries

| 115 Path | Purpose | STRM Task | Cache Task | Emby Library |
|---|---|---|---|---|
| `/Series` | TV series | `<id>` | `<id>` | `<id>` |
| `/Movie` | Movies | `<id>` | `<id>` | `<id>` |
| `/Airing` | `sub` target | `<id>` | `<id>` | `<id>` |

- Staging directory (offline downloads, share saves, uploads): `/Incoming`
- Movies vs anime movies placement: describe host policy here

## Host-Specific Rules

Document any host-specific conventions here (e.g. extra local subtitle copy, custom ignore patterns).
