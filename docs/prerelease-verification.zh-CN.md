# Core 预发行包离线验证

[English](prerelease-verification.md) | 简体中文

可选方案兼容 PR #23 在 `1f42ac7b` 的 Linux amd64 包格式，可独立于打包和发布流程运行。仓库没有已批准签发者。GitHub 身份、公开 GPG 公钥、工作流账号检查和随包公钥均不能授予信任。

## 审批与签名

发行和安全负责人共同核准包外只读策略目录及其可信来源，冻结下载目录。策略过旧、时钟不可信或审查不全均停止。独立锁定验证器与工具，使用支持 SSHSIG 的 OpenSSH（实测 10.5p1）及 Python 3.11+。

授权行严格使用以下单空格格式（仅为占位符）。UTC 起止时间均必填，每把公钥一行，全部对应同一精确主体，主体须匹配 `[A-Za-z0-9][A-Za-z0-9._@+-]*`。使用 ASCII 和 LF 行尾，不允许空行或其他指令。撤销行仅取公钥部分，公钥后可加单空格及可打印 ASCII 注释。origin 仅允许下列字段，所有 JSON（含 SBOM）逐层拒绝重名键。构建元数据要求字段唯一、ASCII 和 LF 行尾。

```text
PRINCIPAL valid-after="YYYYMMDDHHMMSSZ",valid-before="YYYYMMDDHHMMSSZ" ssh-ed25519 BASE64
```

- `allowed_signers` 使用 OpenSSH 格式，只批准精确主体、限定有效期的 Ed25519 裸公钥，禁用通配符和 CA。审批时核对主体与签发方、根版本的映射。
- `revoked` 每行一把撤销公钥，空文件须明确批准。轮换时短暂批准双钥，再撤销旧钥并移除授权。每次安装按当前策略复验，无历史时间戳豁免。
- `origin.json` 为无重复键的 UTF-8 JSON 对象。非空字符串字段包括 `publisher`（主体）、`issuer`、`rootVersion`、`builder`（不可变构建记录）、`source`（仓库和构建配方）、`version`、`commit`（40 位十六进制）、`manifest`（SHA256SUMS 的 SHA-256）、`review`（留存审查报告的 SHA-256）。十六进制小写，整数 Unix 秒 `validAfter` 含起点、`validBefore` 不含终点。保留原始字节。独立核实报告摘要和签发方映射。工具绑定声明，无法证明声明真实或策略分发可信。

经批准的服务对 SHA256SUMS 原始字节做 SSHSIG 签名，命名空间为 `inferbraid-prerelease-` 拼接 origin.json 的小写 SHA-256。包中仅追加 SHA256SUMS.sig。**整个验证命令成功**后才可执行包内程序，仅 SSH 成功提示不足。

```sh
python3 -B scripts/tests/test_verify_prerelease.py
python3 -B scripts/verify-prerelease.py "$D" "$POLICY" "$VERSION" "$COMMIT"
```

测试仅在私有临时目录生成一次性身份。保存退出码、指纹、策略、输出和工具版本。工具检查九项制品、规范清单、构建元数据及 CycloneDX 基础结构。另验 SBOM 模式和覆盖率、归档各层、镜像 ID、提取程序一致性及适用的仓库镜像摘要。在获批提交重跑独立构建、API 双基线和发行门禁。

## 每版审查证据

记录工具和漏洞库摘要、时效、依赖来源与校验值、许可原文、声明、发现及签批处置。包含内嵌 Dashboard、Go 标准库、镜像系统包和单独交付的插件。仅使用本地库，缺证据停止审批。

```sh
export GOPROXY=off GOTOOLCHAIN=local CGO_ENABLED=0 GOOS=linux GOARCH=amd64
go list -mod=readonly -deps -f '{{with .Module}}{{.Path}} {{.Version}} {{.Dir}}{{end}}' ./cmd/inferbraid | sort -u
go version -m "$CORE"
(cd dashboard && npm --offline sbom --package-lock-only --sbom-format=cyclonedx)
govulncheck -db "file://$DB" -mode binary "$CORE"
```

逐项核对模块目录 LICENSE、NOTICE 和锁文件缺许可或完整性字段的依赖。DB 为解压后的 Go 漏洞库绝对路径。使用经批准的离线扫描器另扫原始镜像及 npm 清单。重新生成时仍须保留原始 SBOM。
