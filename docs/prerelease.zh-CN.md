# Core 预发布演练

[English](prerelease.md) | 简体中文

预发布标签只执行只读检查，跳过仓库登录、发布与匿名下载验证。仅由主人触发新正式标签。禁止重跑保护生效前的历史工作流。离线执行 `python3 -B scripts/tests/test_release_channel.py` 检查分流与重跑。

## 本地待签制品

使用核准提交的全新干净检出、隔离 Docker 和 Linux amd64 主机。要求 Go 1.26.0、Node 22.22.0、npm 10.9.4、Syft 1.38.0、Python 3.11+、curl、sha256sum、Docker Buildx，docker save 需包含 OCI index。记录构建器、基础镜像、软件包来源和工具校验值。Alpine 标签及包可能变化，批准前独立重建比对，审查许可与漏洞。另跑[发布门禁](../CONTRIBUTING.md#public-core-releases)，包括 API 双基线。本演练不能单独证明可发布。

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
