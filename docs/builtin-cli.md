# LitePan 内置 CLI

基于 [Ponphil/LitePan v1.0.0](https://github.com/Ponphil/LitePan/tree/v1.0.0)。
第一阶段提供状态、目录浏览和 115 分享。整理、撤销、订阅及发布等命令仍使用独立 Python CLI。
两者的命令名相同，建议用绝对路径或 `docker exec` 明确选择版本。

## 构建与启动

使用 Go 1.27.4 和仓库自带的 Web 资源。修改前端后按 Dockerfile 重新构建前端。

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -tags fuse -trimpath \
  -ldflags="-s -w -X litepan/internal/buildinfo.Version=v1.0.0-cli.1-dev" \
  -o litepan ./cmd/litepan
```

无参数和 `litepan serve` 都会启动原服务。CLI 子命令连接已启动的实例，沿用服务端账号、目录缓存和授权，不会再次启动调度器。
手动指定过 `--data-dir` 时，在调用端设置相同的 `LITEPAN_DATA_DIR`。Unix Socket 位于数据目录中的 `.cli/litepan.sock`，目录权限 0700，Socket 权限 0600。请使用服务进程所属用户和可信的数据目录。

升级前备份完整数据目录、密钥和现有二进制。首次启动会执行迁移 10001，增加分享凭据表。
请先使用独立数据目录测试。多个实例同时使用同一组刷新令牌可能导致续期冲突。
不要将生产数据库挂到测试实例中。回滚时先停止新实例，恢复原版程序及配套备份。

## 使用

以下命令假设在运行此分支的主机上执行。Docker 用户可将 `./litepan` 替换为 `docker exec -i <容器名> /app/litepan`。

```sh
./litepan status --json
./litepan ls / --account 1 --refresh --json
./litepan share ls - --json < share.txt
./litepan share ls - --cid 12345 --json < share.txt
./litepan share save - --to /待整理 --json < share.txt
```

`-` 从标准输入读取整段文本。支持 115.com、115cdn.com、115pan.com、115vod.com、anxia.com 的 /s/ 链接、share.115.com 以及 `#分享码-提取码#`。可以单独传 `--password` 覆盖提取码。建议把敏感信息放在标准输入中，避免出现在 shell 历史和进程列表里。

预览走服务端的匿名网页接口。预演会解析所选 115 Open 账号的目标目录。`/` 对应该账号配置的根目录。实际转存会重新读取分享，提交当时的全部顶层项目。分享的内容可能在预演后变化。

## 凭据和提交

115 Open 授权继续使用 LitePan 原有流程。现有账号由服务端维护 OAuth，新账号扫码依赖系统设置中的 OAuth 代理，默认是 `https://oauth.litepan.top`。Fork 没有独立的 115 应用 ID，第三方授权服务的可用性和使用权限取决于服务提供者。

转存另需同一账号的 115 网页 Cookie。仅在服务端本机通过管道录入，以下示例使用 Bash。只输入 Cookie 值，省略 `Cookie:` 前缀。

```bash
read -rsp '115 Cookie: ' cookie && printf '%s' "$cookie" | ./litepan share login --account 1
unset cookie
./litepan status --account 1 --json
./litepan share save - --to /待整理 --account 1 --commit --json < share.txt
./litepan ls /待整理 --refresh --json
```

`share login` 和实际提交都会比对 Cookie 的 UID 与 Open 账号资料，并检查网页登录状态。凭据按账号使用 AES-GCM 加密存入 `litepan.db`，密钥来自 LitePan 的 `secret.key` 或 `LITEPAN_SECRET_KEY`。密钥和数据库一起泄露仍可解密，请保护备份。管理端账号查询不再返回 115 Open 令牌，编辑账号时留空可保留原授权。

`share_cookie_configured` 仅表示已保存凭据。Cookie 失效后重新录入。`./litepan share logout --account 1` 删除本机实例中保存的 Cookie，保留 OAuth。`committed: true` 表示 115 已受理，超时请先核对目录，避免重复转存。转存不支持撤销。

## 远程使用

推荐 SSH 进入主机后运行，或将分享文本通过 SSH 标准输入传给容器。
远程 HTTPS 调用可使用 `--host` 或 `LITEPAN_HOST`，并通过 `LITEPAN_COOKIE` 提供该实例的管理员会话。远程模式禁止录入和删除分享 Cookie。`--account` 优先于 `LITEPAN_ACCOUNT_ID`，默认值为 1。
