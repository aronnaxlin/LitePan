# HTTP Gateway and Friend Request Portal

Read when operating LitePan remotely through the built-in Cloudflare-ready HTTP gateway or managing the friend request queue and portal accounts.

## Enabling the Built-In Gateway

The gateway runs inside the same `litepan serve` process on a dedicated listener so the LitePan Admin WebUI (`:5211`) stays isolated from the external tunnel:

- `--gateway-listen` / `LITEPAN_GATEWAY_LISTEN`: bind address(es), e.g. `:8765` or `127.0.0.1:8765,172.19.0.1:8765`
- `LITEPAN_GATEWAY_TOKEN` (fallback `GATEWAY_TOKEN`): admin Bearer token for `/run`, `/job/<id>`, `GET /queue`, `POST /queue/<id>`
- `LITEPAN_QUEUE_TOKEN` (fallback `QUEUE_TOKEN`): submit-only Bearer token for `POST /queue`
- `LITEPAN_PORTAL_SESSION_SECRET` (fallback `SESSION_SECRET`): enables the friend portal at `/portal/*` when non-empty
- `LITEPAN_PORTAL_PREFIX`: public portal path prefix (default `/portal`)

## Gateway HTTP API

All responses are JSON (`Cache-Control: no-store`).

| Method & Path | Auth | Purpose |
|---|---|---|
| `GET /health` | none | Health check (`{"ok": true}`) |
| `POST /run` | `GATEWAY_TOKEN` | Execute CLI args synchronously (`600s` timeout) or asynchronously (`"async": true`, returns `202 {"job": "<id>"}`); optional `"stdin"` supported for `share ls -`, `share save -`, and `organize apply -` |
| `GET /job/<id>` | `GATEWAY_TOKEN` | Poll async job status (`running`, `done`, `timeout`, `error`, `lost`) |
| `GET /queue[?status=pending]` | `GATEWAY_TOKEN` | List friend anime/media requests |
| `POST /queue` | `QUEUE_TOKEN` or `GATEWAY_TOKEN` | Submit `{who, text}` (caps: 50 pending, 10/user/day, 500 chars) |
| `POST /queue/<id>` | `GATEWAY_TOKEN` | Update `{status: "done"|"rejected"|"pending", note}` |

### `/run` Safety Boundaries

- Blocks `login`, `logout`, `config`, `skill`, `upload`, `serve`, `gateway`, `portal`, `share login`, `share logout`, `tmdb login`, and flags `--host`, `--data-dir`, `--listen`, `--strm-dir`, `--gateway-listen`.
- Allows multi-line 115 share text/codes (`\n`, `\r`, `\t`, up to 4096 chars) directly in `share ls` / `share save` arguments, OR via `"stdin"` (`share ls -`, `share save -`, `organize apply -`, up to 512 KiB).
- Rejects control/format/surrogate/private-use/unassigned Unicode characters (outside standard whitespace) and caps argument count (`64`) and length (`1024`, or `4096` for URLs/magnets/share text).
- Child CLI invocations run with a sanitized environment containing only the server's `LITEPAN_DATA_DIR` (never gateway tokens, portal secrets, or `LITEPAN_SECRET_KEY`).
- Always use `"async": true` for long-running operations (`sub run --commit`, `offline add --wait`, `task publish` without `--detach`) to avoid Cloudflare 100s / sync timeouts.

## Local CLI Management

```bash
litepan gateway queue --status pending --json
litepan gateway resolve <id> --status done --note "Added to S02 subscription" --json
litepan gateway jobs --limit 20 --json
litepan gateway job <job_id> --json

# Manage friend portal users (local Unix socket only; compatible with scrypt hashes)
litepan portal user list
litepan portal user add alice
litepan portal user del alice

# One-time migration from legacy Python litepan-gateway / litepan-portal state files
litepan gateway import \
  --queue /var/lib/litepan-gateway/queue.json \
  --jobs /var/lib/litepan-gateway/jobs.json \
  --users /var/lib/litepan-portal/users.json
```
