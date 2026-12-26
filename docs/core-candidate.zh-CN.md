# Core 离线候选 · v1.0.0-rc.1

[English](core-candidate.md) | 简体中文

**发布要点**　应用继续使用同一个 OpenAI Chat 模型名，管理员可以切换后端、模拟故障并恢复路由。移除旧安装前，可先从 v0.1.0-beta.2 离线演练升级。此版本号仅标识本地评估包，未在 GitHub 发行，未通过生产验收。

| 范围 | 候选边界 |
| --- | --- |
| Linux amd64 Core 二进制 | 待独立复现。单进程 merged、SQLite、内置 API Key 和 Chat，仅合成数据与回环 HTTP。 |
| Core 镜像 | 可选离线身份核对。容器部署需单独取证。 |
| Kubernetes Operator | 独立模块与发行，本次不含。 |
| CP/DP 分离、PostgreSQL、HA、外置插件与委托调度 | 本次按实验处理，未验证混跑或在线迁移。 |
| 生产 | 不开放。缺目标身份与供应链核验、真实引擎和入口、恢复与撤销演练、容量、连续七天长稳和三十天试点证据。无性能结论。 |

参阅[功能与生产门禁](features.zh-CN.md#生产验收)、[监听与参数](quickstart.zh-CN.md)和 [Admin API](../api/admin/v1/openapi.yaml)。未签字行不纳入支持。核心演练失败则保留原 Beta 基线，停止扩量，换包后重验受影响路径。

## 离线安装

使用一次性 Linux x86_64 环境、普通用户、Bash、GNU coreutils、Node 22 和匹配的 npm。独占回环端口 18080、19090、18081。禁用外网，清除代理、凭证和 Node 环境覆盖。无需源码、在线仓库、Go 或生产密钥。

从解包根目录执行。通过独立可信渠道核对 SHA256SUMS 的 SHA-256，清单需覆盖两个二进制、构建信息、说明、示例、依赖清单与锁文件，以及用同版 npm 按锁文件预热的独立 npm-cache。缺件或有未受信的额外文件则停止。逐一比对两个构建提交与获准包清单。校验和本身无法证明来源。

```bash
set -euo pipefail
umask 077
test "$(uname -sm)" = 'Linux x86_64'
read -r -p "Trusted SHA256SUMS digest: " digest
[[ "$digest" =~ ^[a-f0-9]{64}$ ]]
printf '%s  SHA256SUMS\n' "$digest" | sha256sum -c -
sha256sum -c SHA256SUMS
rc=v1.0.0-rc.1
beta=v0.1.0-beta.2
work=$(mktemp -d /tmp/inferbraid.XXXXXXXX)
echo "$work"
for v in "$beta" "$rc"; do
  f="dist/inferbraid-$v-linux-amd64"
  grep -Fx "version=$v" "$f.buildinfo"
  grep -Fx 'platform=linux/amd64' "$f.buildinfo"
  read -r -p "Trusted $v commit: " commit
  [[ "$commit" =~ ^[a-f0-9]{40}$ ]]
  grep -Fx "commit=$commit" "$f.buildinfo"
  install -m 0700 "$f" "$work/"
done
cp examples/node/{candidate.mjs,package.json,package-lock.json} "$work/"
cp -R npm-cache "$work/cache"
(
  cd "$work"
  npm ci --offline --ignore-scripts --no-audit --no-fund --cache "$work/cache"
  node candidate.mjs
)
```

## 预期轨迹与恢复

[演练脚本](../examples/node/candidate.mjs)先检查两个版本字符串，再创建私有状态目录，分别随机生成一次性 Admin 和调用方密钥。模拟服务通过上游模型区分两个池。SDK 关闭重试，每行 SDK 输出均要求恰好一次模拟调用。

1. **clean** 全新启动候选。Admin 写草稿、预览并发布 A。提交和应用修订须一致且已准入。OpenAI Node 6.15.0 返回 200 A。携带 If-Match 修改路由后，发布前仍返回 A。
2. 基于当前修订发布 B。先得到 200 B，再注入故障得到 503 B。以 B 为基线重新发布指向 A 的新路由，应得到第三个不同的已准入修订和 200 A。恢复策略不重放历史选择集，也不撤销已生效的撤权。
3. **source** 单独安装 Beta.2，确认 200 A。冻结变更、排空后停机，保留整个目录，包括 SQLite 附属文件和密钥。**upgrade** 用候选打开副本。候选停机后，**fallback** 用 Beta.2 打开另一份原始副本。两次均应准入原修订并返回 200 A，最后输出 PASS，进程退出。
4. 冷回退仅适用于期间无写入、无撤权的演练。禁止用 Beta.2 打开升级后的文件。状态分叉、停机不确定或撤权证据不全时保持隔离，禁止恢复过期快照。失败时在安装目录外保存脱敏阶段、HTTP 状态、修订、包摘要、时间和修正记录。核对端口、权限、版本后从头复验。不要导出状态或令牌。

## 可选镜像与卸载

仅在有已校验归档、匹配的镜像构建信息和隔离的本地 Docker 时离线验证镜像 ID 和版本。加载可能覆盖本地标签，使用全新守护进程，结束后销毁该环境。

```bash
info="dist/core-image-$rc.buildinfo"
grep -Fx "version=$rc" "$info"
docker load -i "dist/inferbraid-core-image-$rc.tar"
image=$(sed -n 's/^image=//p' "$info")
id=$(docker image inspect --format '{{.Id}}' "$image")
grep -Fx "imageId=$id" "$info"
test "$(docker run --rm --pull=never --network none "$id" version)" = "$rc"
```

记录结果后核实三个端口均已释放。若中断，先仅停止本次残留进程并确认退出。只删除临时安装及其中的依赖、数据和密钥。输入包按留存要求另行处理。

```bash
[[ "$work" =~ ^/tmp/inferbraid\.[[:alnum:]]{8}$ ]]
rm -rf -- "$work"
test ! -e "$work"
```
