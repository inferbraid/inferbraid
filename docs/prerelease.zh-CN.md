# Core 预发布演练

[English](prerelease.md) | 简体中文

预发布标签只执行只读检查，跳过仓库登录、发布与匿名下载验证。仅由主人触发新正式标签。禁止重跑保护生效前的历史工作流。离线执行 `python3 -B scripts/tests/test_release_channel.py` 检查分流与重跑。

## GHCR 只读预检

创建标签前，发布人可在 Actions 中选择 **Core GHCR preflight**，选择 main 并输入
正式版本号（如 `v1.0.0`）。只接受首次手动触发。任务仅有只读权限，分别使用
Actions 令牌和匿名身份检查固定包 `ghcr.io/inferbraid/inferbraid/core`。
请核对两组结果，跳过任务不能作为通过证据。

除下述例外，两种身份均须能读取标签列表，并收到目标版本明确的 `MANIFEST_UNKNOWN`。
版本冲突或状态不明均停止。401、403 或普通 404 无法证明包不存在。
请负责人先核对包是否存在、是否公开及 Actions 访问权限，再决定是否单独初始化。
通过预检不能证明可推送或已独立签验，也不会预留标签。
离线测试命令为 `python3 -B scripts/tests/test_ghcr_preflight.py`。

## v1.0.0 单次例外

负责人仅批准本版免签。预检仅允许匿名获取 GHCR **令牌**返回 HTTP 401，
仍须鉴权读取包列表并明确确认目标版本不存在。推送后使用现有登录按摘要拉取，
核对镜像 ID 和可执行文件后才创建发行。干净环境匿名回下载全部 11 个附件，
按发布任务传递的校验清单摘要验证，加载归档、比对程序并进行模拟短验。
其他版本仍须匿名验证 GHCR。

仅复用固定 SHA-256 的公开 Beta.2 第三方源码包。封包前核对两层 Alpine 包清单、
Go 依赖、Dashboard 锁文件和构建脚本。若有变化，停止并在创建标签前审核更新的
对应源码。详见[安装和校验步骤](../deploy/core/RELEASE_NOTES.v1.0.0.md)。

## 正式标签权限与竞态边界

主人创建正式标签前须独立核对以下条件，授权不明时禁发。

- 仓库变量 `RELEASE_OWNER_ID` 指定获批 GitHub 账号的数字 ID。限制变量修改、标签创建和工作流变更权限，要求提交经审核，标签规则禁止移动、删除与绕过。仅凭受保护标记无法证明规则齐全。旧标签携带的历史工作流仍有风险。
- 工作流须能读取已存在的 GHCR 包，并独占版本标签写入权。核实禁止覆盖策略或在外部确保单一写者。包可见性不明时停发，首次建包也需单独处理。
- 写任务只接受原主人首次运行。推送前核对远端标签最终提交、含草稿的发行列表和镜像 manifest。创建前再核对标签、发行与已推摘要，仅以 `--verify-tag --latest=false` 新建。Latest 由主人另行决定。禁止重跑。

只读构建任务核对提交，从未启动的 Linux amd64 容器复制程序，与已测二进制比对。制品 ID 和清单 SHA256 经作业输出独立传递，清单绑定运行编号、尝试次数、提交、版本、平台、镜像名及 ID、二进制、校验文件、构建信息与归档。写任务加载前严格核对文件集合和内容，再次从未启动的容器比对程序，推送前使用相同 Docker 配置复核标签对应的镜像 ID。须使用全新隔离运行器和独占 Docker 守护进程。此机制只保护可信工作流内的交接，构建端失陷时可同时更改输出和文件，除 v1.0.0 外仍须独立签名。

GitHub 与 GHCR 无法联合加锁，外部并发写入仍可能发生在检查与操作之间。推送结果不明、留下草稿或后置冲突时立即停止，由主人核对标签、摘要、附件与 Latest，禁止自动覆盖、删除或续跑。只读构建及关闭检出凭据持久化可减少暴露，写任务仍信任经审核的标签内发布脚本、制品和 Actions。打标签前须独立完成供应链审批。

## 本地待签制品

使用核准提交的全新干净检出、隔离 Docker 和 Linux amd64 主机。要求 Go 1.26.12、Node 22.22.0、npm 10.9.4、Syft 1.38.0、Python 3.11+、curl、sha256sum、Docker Buildx，docker save 需包含 OCI index。记录构建器、基础镜像、软件包来源和工具校验值。Alpine 标签及包可能变化，批准前独立重建比对，审查许可与漏洞。另跑[发布门禁](../CONTRIBUTING.md#public-core-releases)，包括 API 双基线。本演练不能单独证明可发布。

```bash
set -eu
export VERSION=v0.1.0-alpha.2 IMAGE_REPOSITORY=local/inferbraid-drill
(cd dashboard && npm ci && npm run build)
make artifacts-core
scripts/check-release-artifacts.sh
INFERBRAID_PUBLIC_DRILL_ARTIFACT_DIR=dist scripts/verify-public-release.sh
make artifacts-image
scripts/prepare-prerelease.sh
```

保留原输出目录。重建 SBOM 可能改变时间戳和标识。镜像清单与 Dashboard 锁文件清单范围不同。区分归档 manifest 摘要、镜像配置 ID、压缩文件校验值和远端仓库 digest。

**分发前停止。** 仓库未提供可核验的发行信任根。发行与安全负责人须独立核准发布者、主体、签发方、根版本、有效期与轮换流程。通过获批服务对 SHA256SUMS 签名，绑定源码提交与全部制品，保留分离签名与验签证据。身份缺失、过期、撤销或未经批准时，即使签名有效也拒绝。不得直接信任附件中的公钥。

## 独立安装与重跑

经独立渠道验签并确认主体授权后，在全新隔离的 Docker 和核准检出中，将 D 设为下载目录绝对路径，导出 VERSION 为获批的预发布版本。

```bash
set -eu
(cd "$D" && sha256sum -c SHA256SUMS)
chmod +x "$D/inferbraid-$VERSION-linux-amd64"
INFERBRAID_PUBLIC_DRILL_ARTIFACT_DIR="$D" scripts/verify-public-release.sh
docker load -i "$D/inferbraid-core-image-$VERSION.tar.gz"
id=$(sed -n 's/^imageId=//p' "$D/core-image-$VERSION.buildinfo")
test "$(docker run --rm --network none --pull=never "$id" version)" = "$VERSION"
installed=$(mktemp)
docker run --rm --network none --pull=never --entrypoint /bin/cat "$id" /usr/local/bin/inferbraid > "$installed"
cmp "$installed" "$D/inferbraid-$VERSION-linux-amd64"
```

主人核对远端标签提交，串行操作，仅新建预发布并明确禁用 Latest，不设镜像别名、不编辑、不替换附件。冲突或超时立即停止，将 REST 发布 JSON 与**含签名文件的原始获批目录**比较，单独复核 Latest。

```bash
python3 scripts/check-prerelease-replay.py "$VERSION" "$D" < release.json
```

完全一致时无需操作。缺摘要、草稿、差异或查询失败均交主人核查，禁止覆盖重试。
