# InferBraid Core v1.0.0 · Linux amd64

This release is **unsigned** by owner approval for v1.0.0 only. Checksums detect
changes and do not authenticate the publisher. GHCR requires authorized access.
Download all eleven release assets into an empty directory. Verify SHA256SUMS
against an independently obtained hash, then check every file before running
the binary or loading the same build from the offline Docker archive. Use a
clean Docker environment to avoid replacing a local tag.

本次仅 v1.0.0 经负责人批准**免签**。校验和可检测文件变化，无法证明发布者身份。
GHCR 需要授权访问。请将全部 11 个发行附件下载到空目录，先通过独立渠道核对
SHA256SUMS 摘要，再校验所有文件。可直接执行二进制，或在干净的 Docker 环境
加载同一构建的离线镜像，避免替换本地同名标签。

```bash
sha256sum -c SHA256SUMS
chmod +x inferbraid-v1.0.0-linux-amd64
./inferbraid-v1.0.0-linux-amd64 version
docker load -i core.tar
docker run --rm --network none --pull=never --platform linux/amd64 ghcr.io/inferbraid/inferbraid/core:v1.0.0 version
```

Authorized alternative after signing in to GHCR · 已登录且获授权的用户也可按摘要拉取

```bash
docker pull --platform linux/amd64 ghcr.io/inferbraid/inferbraid/core@{{IMAGE_DIGEST}}
```

The registry digest identifies the pushed manifest. SHA256SUMS covers the archive
bytes. Keep LICENSE, THIRD-PARTY-NOTICES.txt and the matching third-party source
archive together. [Quickstart](https://github.com/inferbraid/inferbraid/blob/v1.0.0/docs/quickstart.md)

镜像仓库摘要对应推送的清单，core.tar 文件摘要见 SHA256SUMS。请保留 LICENSE、
THIRD-PARTY-NOTICES.txt 和配套第三方源码归档。[快速开始](https://github.com/inferbraid/inferbraid/blob/v1.0.0/docs/quickstart.zh-CN.md)

Engine checks use mocks only. Real GPU inference, endurance, formal performance
testing and production acceptance remain unverified.

引擎仅使用模拟上游验证。未做真实 GPU 推理、长稳、正式性能测试或生产验收。
