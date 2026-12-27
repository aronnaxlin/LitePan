# LitePan 内置 CLI

基于 [Ponphil/LitePan v1.0.0](https://github.com/Ponphil/LitePan/tree/v1.0.0)。
当前已完成**阶段 1**（状态、目录、115 分享）与**阶段 2**（文件操作与流水账回滚、缓存、STRM/刮削、Emby、定向发布、离线下载、流式上传）。媒体识别/TMDB/整理计划（阶段 3）和资源搜索/追番/Skill（阶段 4）将按计划继续迁入。
在完全替换独立 Python CLI 之前，建议用绝对路径或 `docker exec` 明确选择二进制版本。

## 构建与启动

使用 Go 1.27.4 和仓库自带的 Web 资源。修改前端后按 Dockerfile 重新构建前端。

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -tags fuse -trimpath \
  -ldflags="-s -w -X litepan/internal/buildinfo.Version=v1.0.0-cli.2-dev" \
  -o litepan ./cmd/litepan
```

无参数和 `litepan serve` 都会启动原服务。CLI 子命令连接已启动的实例，沿用服务端账号、目录缓存和授权，不会再次启动调度器。
手动指定过 `--data-dir` 时，在调用端设置相同的 `LITEPAN_DATA_DIR`。Unix Socket 位于数据目录中的 `.cli/litepan.sock`，目录权限 0700，Socket 权限 0600。请使用服务进程所属用户和可信的数据目录。

升级前备份完整数据目录、密钥和现有二进制。首次启动会执行迁移：
- `10001`：增加 `cli_share_cookies`（按账号 AES-GCM 加密的 115 网页 Cookie）。
- `10002`：增加 `cli_journals`、`cli_publish_jobs`、`cli_kv` 独立 CLI 状态表，不修改上游业务表结构。

请先使用独立数据目录测试。多个实例同时使用同一组刷新令牌可能导致续期冲突，不要将生产数据库挂到测试实例中。回滚时先停止新实例，恢复原版程序及配套备份。

## 命令速查

以下命令假设在运行此分支的主机上执行。Docker 用户可将 `./litepan` 替换为 `docker exec -i <容器名> /app/litepan`。
通用选项 `--account ID`（默认 1）、`--json`、`--quiet`/`-q`、`--host https://...` 可放在命令任意位置。

### 文件操作与流水账回滚

所有写操作默认只预演并输出冲突投影（`projected.conflicts`），显式加 `--commit` 才执行；每次写操作会轮询确认 115 最终一致性、在移动后重查新 `file_id`，并写入 `cli_journals`：

```sh
./litepan status --json
./litepan ls / --dirs --parse --refresh --json
./litepan tree /Animate --depth 3 --json
./litepan find "Frieren" --under /Animate --json
./litepan mkdir /Incoming --commit --json
./litepan mv /Incoming/a.mkv "/Animate/Frieren (2023) {tmdb-209867}/Season 01" --as "Frieren (2023) S01E01.mkv" --commit --json
./litepan rename /Incoming/old.mkv new.mkv --commit --json
./litepan rm /Incoming/tmp.mkv --commit --json
./litepan organize history --json
./litepan organize undo [JOURNAL_ID] --commit --json
```

### 缓存、STRM、刮削、Emby 与定向发布

```sh
./litepan cache list | refresh <id> | stop <id> | stats | clear --yes
./litepan strm list | run <id> [--mode auto|full|branch] [--wait] | stop <id> | toggle <id>
./litepan strm settings [--set-base-url URL] | dir-status <目录> | generate-here <目录>
./litepan strm scrape run --task <id> [--wait] | stop | progress | items --task <id> -k <关键词>
./litepan strm scrape rematch <item> --tmdb <id> --task <task_id> [--type tv|movie]
./litepan strm scrape rescrape <item> --task <task_id> | mark-normal <item> --task <task_id> | reindex --task <id> | settings
./litepan emby libraries [--config-id ID] | refresh --library <id> [--config-id ID] | test | config

# 按库路径绑定 Emby 媒体库 ID（存于 cli_kv，定向发布时自动按落点选库）
./litepan task bindings set /Animate <emby_library_id>
./litepan task bindings list

# 定向入库：逐目录生成 STRM → 仅刮落点作品（新片按 {tmdb-xxx} 单作品匹配）→ 刷对应 Emby 库
./litepan task publish "/Animate/Frieren (2023) {tmdb-209867}" --detach --json
./litepan task job <job_id> --json
./litepan task list --json
./litepan task health --json
./litepan task pipeline --strm-task 1 --cache-config 1 --emby-library <id> --json
```

### 离线下载与流式上传

```sh
./litepan offline caps --json
./litepan offline add "magnet:?xt=urn:btih:..." --dest /云下载 --wait --json
./litepan offline wait <task_id>... --json
./litepan offline list --refresh --json
./litepan offline rm <task_id>... --json

# 上传默认只预演；--commit 时经 /api/cli/upload 流式投递并在失败后自动 resume 重试
./litepan upload add ./video.mkv --dest /云下载 --json
./litepan upload add ./season -r --dest /云下载 --on-conflict rename --include "*.mkv" --commit --json
./litepan upload list --active --json
./litepan upload pause|resume|rm <task_id>... [--delete-file]
./litepan upload clean --json
./litepan upload concurrency [1-5]
```

### 115 分享查看与转存

```sh
./litepan share ls - --json < share.txt
./litepan share ls - --cid 12345 --json < share.txt
./litepan share save - --to /待整理 --json < share.txt
```

`-` 从标准输入读取整段文本。支持 `115.com`、`115cdn.com`、`115pan.com`、`115vod.com`、`anxia.com` 的 `/s/` 链接、`share.115.com` 以及 `#分享码-提取码#`。可以单独传 `--password` 覆盖提取码。

## 凭据与安全边界

115 Open 授权继续使用 LitePan 原有流程。现有账号由服务端维护 OAuth，新账号扫码依赖系统设置中的 OAuth 代理，默认是 `https://oauth.litepan.top`。Fork 没有独立的 115 应用 ID，第三方授权服务的可用性和使用权限取决于服务提供者。

转存另需同一账号的 115 网页 Cookie。仅在服务端本机通过管道录入，只输入 Cookie 值，省略 `Cookie:` 前缀：

```bash
read -rsp '115 Cookie: ' cookie && printf '%s' "$cookie" | ./litepan share login --account 1
unset cookie
./litepan status --account 1 --json
./litepan share save - --to /待整理 --account 1 --commit --json < share.txt
./litepan ls /待整理 --refresh --json
```

`share login` 和实际提交都会比对 Cookie 的 UID 与 Open 账号资料，并检查网页登录状态。凭据按账号使用 AES-GCM 加密存入 `litepan.db`，密钥来自 LitePan 的 `secret.key` 或 `LITEPAN_SECRET_KEY`。管理端账号查询不再返回 115 Open 令牌，编辑账号时留空可保留原授权。

## 远程使用

推荐 SSH 进入主机后运行，或通过 SSH 标准输入传给容器。
远程 HTTPS 调用可使用 `--host` 或 `LITEPAN_HOST`，并通过 `LITEPAN_COOKIE` 提供该实例的管理员会话。`/api/cli` 与 `/api/cli/upload` 在 TCP 上均强制要求管理员会话，且远程模式禁止录入和删除分享 Cookie。`--account` 优先于 `LITEPAN_ACCOUNT_ID`，默认值为 1。
