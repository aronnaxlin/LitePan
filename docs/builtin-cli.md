# LitePan 内置 CLI

基于 [Ponphil/LitePan v1.0.0](https://github.com/Ponphil/LitePan/tree/v1.0.0)。
已完成全部四个阶段的功能迁入（与原独立 Python `litepan-cli` 功能对齐），坚持**「CLI 看和做，AI 判断」**原则：所有确定性观测与带验证、可回滚的执行由单二进制完成，语义识别与规划决策留给 AI。

## 构建与启动

使用 Go 1.27.4 和仓库自带的 Web 资源。修改前端后按 Dockerfile 重新构建前端。

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -tags fuse -trimpath \
  -ldflags="-s -w -X litepan/internal/buildinfo.Version=v1.0.0-cli.4-dev" \
  -o litepan ./cmd/litepan
```

无参数和 `litepan serve` 都会启动原服务。CLI 子命令连接已启动的实例，沿用服务端账号、目录缓存、TMDB 设置与授权，不会再次启动调度器。
手动指定过 `--data-dir` 时，在调用端设置相同的 `LITEPAN_DATA_DIR`。Unix Socket 位于数据目录中的 `.cli/litepan.sock`，目录权限 0700，Socket 权限 0600。

升级前备份完整数据目录、密钥和现有二进制。首次启动会执行迁移：
- `10001`：增加 `cli_share_cookies`（按账号 AES-GCM 加密的 115 网页 Cookie）。
- `10002`：增加 `cli_journals`、`cli_publish_jobs`、`cli_kv` 独立 CLI 状态表，不修改上游业务表结构。

请先使用独立数据目录测试，不要将生产数据库挂到测试实例中。

## 命令总览

运行 `litepan --help` 或 `litepan <command> --help` 查看精简无框帮助。通用选项 `--account ID`（默认 1）、`--json`、`--quiet`/`-q`、`--host https://...|local` 可放在命令任意位置。

### 媒体分诊、TMDB 与计划整理

```sh
litepan intake /Incoming --json
litepan explain "[Group] Show - 01.mkv" --name --json
litepan scan /Animate --json
litepan doctor /Animate /Movie --verify-tmdb --json

litepan tmdb search "Frieren" --translations --json
litepan tmdb show 209867 --type tv --json
litepan tmdb season 209867 1 --json
litepan tmdb name 209867 --season 1 --json
printf '%s' "$TMDB_TOKEN" | litepan tmdb login    # 仅限服务端本机

litepan organize plan /Incoming -o plan.json
litepan organize validate plan.json --json
litepan organize apply plan.json --json                                 # 预演 + 冲突投影
litepan organize apply plan.json --commit --publish --detach --json     # 提交 + 流水账 + 定向入库
litepan organize history --json                                         # 别名：organize journal
litepan organize undo [JOURNAL_ID] --commit --json
```

### 文件操作与流水账

所有写操作默认只预演，显式加 `--commit` 才执行并写入 `cli_journals`：

```sh
litepan status --json
litepan ls / --dirs --parse --refresh --json
litepan tree /Animate --depth 3 --json
litepan find "Frieren" --under /Animate --json
litepan mkdir /Incoming --commit --json
litepan mv /Incoming/a.mkv "/Animate/Frieren (2023) {tmdb-209867}/Season 01" --as "Frieren (2023) S01E01.mkv" --commit --json
litepan rename /Incoming/old.mkv new.mkv --commit --json
litepan rm /Incoming/tmp.mkv --commit --json
```

### 资源搜索、115 分享、离线下载、追番与上传

```sh
# 多插件统一搜索（内置 anime_fetcher，支持注册外部 exec / http 插件）
litepan source search "Frieren" --category anime --json
litepan source list | health | enable <name> | disable <name>
litepan source set <name> key=value [--unset key]
litepan source register <name> --kind exec|http --target <path_or_url> --categories movie,tv
litepan source unregister <name>
litepan anime search "Frieren" --source nyaa --sort-by quality --filter resolution=1080p --json
litepan anime resolve "Frieren" --json

# 115 分享查看与转存
litepan share ls - --json < share.txt
litepan share save - --to /Incoming --commit --json < share.txt

# 离线下载
litepan offline caps | list [--refresh] | rm <task_id>...
litepan offline add "magnet:?xt=urn:btih:..." --dest /云下载 --wait --json
litepan offline wait <task_id>... --json

# Mikan RSS 追番订阅（存于 cli_kv）
litepan sub add frieren_s2 --title "葬送的芙莉莲" --tmdb 209867 --rss "<mikan_rss>" --season 2 --episode-offset 12 --filter 1080p
litepan sub list | check [id] | record <id> --hash <info_hash> --ep <N> | remove <id>
litepan sub run [id] --commit --publish --detach --json

# 流式上传（默认预演，--commit 经 /api/cli/upload 推送并自动续传）
litepan upload add ./season -r --dest /云下载 --on-conflict rename --include "*.mkv" --commit --json
litepan upload list [--active] | pause|resume|rm <task_id>... | clean | concurrency [1-5]
```

### 缓存、STRM、刮削、Emby 与定向发布

```sh
litepan task bindings set /Animate <emby_library_id> [--config-id <id>]
litepan task publish "/Animate/Frieren (2023) {tmdb-209867}" --detach --json
litepan task job [job_id] | jobs | list | health
litepan task pipeline [--strm-task ID] [--cache-config ID] [--emby-library ID] [--skip-scrape] [--skip-emby]

litepan strm list | run <id> [--mode auto|full|branch] [--wait] | stop <id> | toggle <id>
litepan strm settings [--set-base-url URL] | dir-status <dir> | generate-here <dir>
litepan strm scrape run|stop|progress|items|rematch|rescrape|mark-normal|reindex|settings
litepan cache list | refresh <id> | stop <id> | stats | clear --yes
litepan emby libraries | refresh --library <id> | test | config
```

### 内置 HTTP 网关与好友点播门户（Cloudflare Tunnel 兼容）

替代独立的 Python `litepan-gateway`（`:8765`）与 `litepan-portal`（`:8766`），直接集成在 `litepan serve` 单二进制中、与主 WebUI（`:5211`）端口隔离，且保持与现有 Cloudflare Tunnel、远程 Agent 调用端和 `users.json`（`scrypt` 哈希）100% 协议兼容：

```sh
# 启用内置网关与 /portal/* 好友点播门户（默认关闭，仅当设置监听地址与令牌时启用）
LITEPAN_GATEWAY_LISTEN=:8765 \
LITEPAN_GATEWAY_TOKEN="<admin_token>" \
LITEPAN_QUEUE_TOKEN="<queue_token>" \
LITEPAN_PORTAL_SESSION_SECRET="<session_secret>" \
./litepan serve --data-dir /data --strm-dir /strm
```

- 环境变量同时兼容旧版名称 `GATEWAY_TOKEN`、`QUEUE_TOKEN`、`SESSION_SECRET`。
- 外部接口：`GET /health`、`POST /run`（同步 600s / `async: true` 3600s）、`GET /job/<id>`、`GET /queue`、`POST /queue`、`POST /queue/<id>`，以及 `/portal/`、`/portal/login`、`/portal/logout`、`/portal/submit`、`/portal/health`。
- 仅在服务端本机管理的 CLI 命令（已从 `/run` 禁止）：

```sh
litepan gateway queue --status pending
litepan gateway resolve <id> --status done --note "已订阅"
litepan gateway jobs --limit 20
litepan portal user list
litepan portal user add alice
litepan portal user del alice

# 一次性迁移旧版 Python 网关队列、任务和门户好友账号（无需重置密码）
litepan gateway import \
  --queue /var/lib/litepan-gateway/queue.json \
  --jobs /var/lib/litepan-gateway/jobs.json \
  --users /var/lib/litepan-portal/users.json
```

### 内置英文 Agent Skill 与配置

二进制内嵌全英文 Agent Skill 文档（`SKILL.md` 及按需读取的参考文档），支持离线输出和一键安装：

```sh
litepan --skill                  # 输出主 SKILL.md
litepan --skill organize         # 输出参考文档（organize / publish / sources / subscription / upload / quirks / local-env）
litepan skill list
litepan skill install [TARGET_DIR] [--stub] [--force]
litepan skill status [--root DIR]

litepan config [--set-fetcher URL] [--add-ignore PATTERN] [--set-verify-attempts N]
```

## 凭据与安全边界

- **115 Open**：沿用 LitePan 原有 OAuth 流程与加密存储；管理端账号查询不再返回明文令牌。
- **115 分享 Cookie**：按账号 AES-GCM 加密存于 `cli_share_cookies`，仅限服务端本机通过 stdin 管道录入（`share login` / `share logout`）。
- **TMDB Token**：直接复用 LitePan 系统设置 `mo_tmdb_api_key` 及代理配置，`tmdb login` 同样仅限服务端本机执行。
- **远程 HTTPS 访问**：使用 `litepan login --host https://... [-u USER] [-p PASS] [--code 2FA]` 保存 `admin_session` 至 `~/.config/litepan-cli/remote.json`（权限 `0600`），或设置 `LITEPAN_HOST` + `LITEPAN_COOKIE`；`litepan logout` 清除会话，`--host local` 或 `config --clear-host` 切回本机 Unix Socket。`/api/cli` 与 `/api/cli/upload` 在 TCP 上强制要求管理员会话，且远程禁止修改 115 Cookie 与 TMDB Token。
