# 快速部署 InferBraid

[English](quickstart.md) | 简体中文

下面用单机 `merged` 模式启动 Core：配置保存在 SQLite，Dashboard 与 Admin REST 使用 `9090`，推理使用 `8080`。二进制和 Docker 二选一；配置入口和验证命令相同。需要 Linux、Bash、curl、OpenSSL 和标准命令行工具；容器方式另需 Docker。

准备一个本地状态目录和独立的管理令牌。后续命令在同一个 Shell 中执行：

```bash
state="${XDG_STATE_HOME:-$HOME/.local/state}/inferbraid"
install -d -m 0700 "$state" "$state/data"
if [ ! -e "$state/admin.token" ]; then
  (umask 077; openssl rand -hex 32 > "$state/admin.token")
fi
```

## 方式 A：运行二进制

从 [GitHub Releases](https://github.com/inferbraid/inferbraid/releases) 选一个实际发布的标签。发布工作流产出 `linux-amd64` 二进制和 SHA-256 校验文件：

```bash
VERSION=vX.Y.Z                  # 替换为已发布的标签
asset="inferbraid-${VERSION}-linux-amd64"
base="https://github.com/inferbraid/inferbraid/releases/download/${VERSION}"
(
  cd "$state" || exit 1
  curl -fLO "$base/$asset" &&
    curl -fLO "$base/$asset.sha256" &&
    sha256sum -c "$asset.sha256" &&
    install -m 0755 "$asset" inferbraid
)
"$state/inferbraid" version
```

还没有发布制品或需要为本机架构构建时，从仓库根目录执行以下命令。使用 `go.mod` 指定的 Go 版本，以及 Node.js 22、npm 和 Make：

```bash
(cd dashboard && npm ci && npm run build) &&
  make build &&
  install -m 0755 bin/inferbraid "$state/inferbraid"
```

在前台启动（另开终端验证）：

```bash
"$state/inferbraid" serve \
  --mode merged \
  --production \
  --admin-token-file "$state/admin.token" \
  --store "sqlite://$state/data/inferbraid.db" \
  --listen 127.0.0.1:8080 \
  --admin-listen 127.0.0.1:9090
```

## 方式 B：运行 Docker 容器

**v1.0.0** 已获批免签，GHCR 需要授权。无权限时请将全部 11 个发行附件下载到
空目录，独立核对 `SHA256SUMS` 摘要后，在干净 Docker 环境执行
`sha256sum -c SHA256SUMS && docker load -i core.tar`，设置
`IMAGE=ghcr.io/inferbraid/inferbraid/core:v1.0.0`，跳过下方拉取和构建命令。

使用 [Releases](https://github.com/inferbraid/inferbraid/releases) 中同一标签的 Core 镜像。需要固定镜像内容时，把 `:<标签>` 换成 `@<core-image-标签.digest 文件中的摘要>`。

```bash
VERSION=vX.Y.Z                  # 替换为已发布的标签
IMAGE="ghcr.io/inferbraid/inferbraid/core:$VERSION"
docker pull "$IMAGE"
```

如果没有可用的发布镜像，可在仓库根目录本地构建。下面以发布工作流同样使用的 Linux AMD64 为例：

```bash
(cd dashboard && npm ci && npm run build) &&
  make artifacts-core VERSION=dev &&
  IMAGE_REPOSITORY=inferbraid/core SAVE_IMAGE=0 make artifacts-image VERSION=dev
IMAGE=inferbraid/core:dev
```

镜像默认以 UID/GID `10001:10001` 运行。下面为常规 Linux Docker 准备可写的数据目录和只读令牌挂载；如果 Shell 已有 root 权限，去掉 `sudo`。容器使用独立的数据目录，不与方式 A 共享数据库。

```bash
install -d -m 0700 "$state/docker"
sudo install -d -o 10001 -g 10001 -m 0700 "$state/docker/data"
sudo install -o 10001 -g 10001 -m 0600 "$state/admin.token" "$state/docker/admin.token"

docker run --rm --name inferbraid \
  --publish 127.0.0.1:8080:8080 \
  --publish 127.0.0.1:9090:9090 \
  --mount "type=bind,src=$state/docker/data,dst=/var/lib/inferbraid" \
  --mount "type=bind,src=$state/docker/admin.token,dst=/run/secrets/inferbraid-admin,readonly" \
  "$IMAGE" serve \
  --mode merged \
  --production \
  --admin-token-file /run/secrets/inferbraid-admin \
  --store sqlite:///var/lib/inferbraid/inferbraid.db \
  --listen :8080 \
  --admin-listen :9090
```

容器里的 `127.0.0.1` 只指向该容器。请使用网关能访问且满足目标校验的上游地址：此配置默认拒绝私有、环回和链路本地地址，容器服务名也不能改变其解析结果。重启会复用挂载目录；备份时一并保留 SQLite 数据和原有的 `.wrapping-key` 文件（或显式提供的包装密钥）。

## 配置并测试首个模型

1. 打开 [Dashboard](http://127.0.0.1:9090/)，用 `admin.token` 的内容登录。保持命名空间和发布组为 `default`。
2. 如果上游需要令牌，先新建 **Upstream credential**，填完整的 Authorization 值（例如 `Bearer <上游令牌>`）。创建 **Backend pool**：选择 **External API**，填一个可达的 HTTPS 上游基址（例如 `https://models.example.test`，不要填完整的 `/v1/chat/completions` 路径）、上游真实模型名，并按需选择凭证。
3. 新建 **Entry**：Host 填 `chat.example.test`，路径前缀填 `/`，按请求模型名匹配。使用公开入口的 API Key 认证并启用 **Use namespace Caller API keys**。创建 **Model route**，将公开模型名 `my-chat` 指向上一步的池，操作类型为 `openai.chat`。
4. 在 **Caller API keys** 中创建一把允许访问该入口和 `my-chat` 的密钥，保存页面显示的值。调用方密钥与上游凭证、管理令牌彼此独立。
5. 打开发布页，对 `default` 组先 **Preview** 再 **Publish**，等待发布收敛和数据面获准入流。保存草稿不会使路由立即生效。

```bash
curl -fsS http://127.0.0.1:9090/readyz
curl -fsS http://127.0.0.1:8080/readyz

read -r -s -p 'Caller API key: ' CALLER_KEY
printf '\n'
curl -fsS http://127.0.0.1:8080/v1/chat/completions \
  -H 'Host: chat.example.test' \
  -H "Authorization: Bearer $CALLER_KEY" \
  -H 'Content-Type: application/json' \
  -d '{"model":"my-chat","messages":[{"role":"user","content":"Hello"}]}'
unset CALLER_KEY
```

要测试 SSE，保留同样的请求头，在请求体中加入 `"stream": true`，并给 curl 加 `-N`。没有模型服务时，可在源码目录运行[本地 Mock 示例](../examples/standalone/)，它会自动完成草稿、预览、发布和请求。自动化配置可用 [Admin REST API](../api/admin/v1/openapi.yaml) 或 `inferbraid apply`、`preview`、`publish` 和 `status`；子命令的 `-h` 会列出参数。

## 常用启动参数

| `serve` 参数 | 用途 |
| --- | --- |
| `--mode merged\|cp\|dp` | 默认 `merged`；分别启动时，`cp` 管配置和发布、`dp` 接推理流量 |
| `--listen` / `--admin-listen` | 推理 / Admin 与 Dashboard 地址，合并模式默认 `:8080` / `127.0.0.1:9090`；拆分 CP 默认使用 mTLS 监听 `:9090` |
| `--release-group` | 实例所属发布组，默认 `default`，需要与发布目标匹配 |
| `--store` | 配置库 DSN；单机用 `sqlite:///绝对路径`，默认 `sqlite:///tmp/inferbraid.db`；DP 不使用 |
| `--production` | 启用严格安全默认值；拒绝空管理令牌和 `test-token`，不会给单机监听自动启用 TLS |
| `--admin-token-file` | 从文件读取管理令牌；`--admin-token` 是开发用参数，不建议把实际令牌放在命令行 |
| `--allow-insecure-admin` | 合并模式下允许未配置生产参数时监听非回环 Admin 地址；仅限开发，与 `--production` 互斥 |
| `--operator-token-file` | 仅 `merged` / `cp` 可选的独立 CRD 写者令牌。首次启用会独占空的 `default` 命名空间和所服务的发布组。见[所有权限制](features.zh-CN.md)。 |
| `--disable-dashboard` / `--dashboard-dir` | 关闭 Dashboard，或改用含 `index.html` 的静态构建目录 |
| `--plugin-trust-file` / `--development-plugins` | 有目录时二选一。后者仅供隔离开发。 |
| `--plugin-catalog-file` | 部署方安装的外置插件目录（JSON）；见[插件开发指南](plugins.zh-CN.md) |
| `--metrics-addr` | 可选的受保护指标监听地址；未设置则不启动独立监听 |
| `--connect-timeout` / `--first-content-timeout` | 上游连接 / 首个有用响应内容超时，默认 `5s` / `30s` |
| `--stream-idle-timeout` / `--request-timeout` | 流空闲 / 整个请求的超时，默认均为 `30s`；长流需一起评估 |
| `--max-concurrent` | 本地并发准入上限，`0` 表示不设上限 |
| `--service-id`、`--tls-cert`、`--tls-key`、`--tls-ca` | 拆分 CP/DP 时的实例身份和 mTLS 材料 |
| `--control-listen` / `--control-url` | CP 同步监听（默认 `:9091`）/ DP 使用的 CP mTLS URL 列表，以逗号分隔；单个会话只连一个 CP |
| `--wrapping-key-file` | 用于保护上游凭证；独立 CP 必填。普通单机 SQLite 路径省略时使用数据库旁的密钥文件 |

完整列表见 `inferbraid serve -h`。`--upstream` 仅限合并开发模式，用于直连演示，不验证配置发布或插件；`--allow-loopback` 只用于本地 Mock。合并模式的 Admin 若需监听非回环地址，须配置 `--production --admin-token-file`，除非明确启用开发旁路。对外部署时，将 Admin 和同步接口限制在管理网络，通过 HTTPS 入口承载流量。上述本地示例不提供高可用。参见[生产验收](features.zh-CN.md#生产验收)和[拆分部署说明](../deploy/core/README.md)。

## 常见问题

- **Dashboard 不显示**：确认访问 `9090`，没有设置 `--disable-dashboard`，且源码构建前生成了 Dashboard 静态资源。
- **`/healthz` 正常、推理 `/readyz` 返回 `503`**：进程已启动，但要等本组计划应用且数据面获准入流。
- **路由找不到或鉴权失败**：核对请求 Host、`model`、入口和发布组；确认传的是 Caller API Key，不是 Admin 令牌。
- **上游调用失败**：从网关所在网络验证上游基址、模型名、凭证和超时。容器部署时以容器看到的地址为准。
