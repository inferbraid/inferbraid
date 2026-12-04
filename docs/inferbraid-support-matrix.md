# InferBraid 版本兼容与支持矩阵（R-02）

本文区分**设计目标**、**Mock 实测**、**真实依赖实测**与**真实模型实测**。未挂证据的组合不得标为「已支持」。Gateway API / EPP 由 O-03 延后，本矩阵标为未支持。

证据入口：`make test-perf` → `tests/perf/out/PERF_REPORT.md`；升级：`make test-upgrade`；网关：`make test-e2e`。

## 1. 证据级别

| 级别 | 含义 | 示例 |
| --- | --- | --- |
| **Design** | 架构/契约文档中的目标，未当作发布承诺 | 架构总纲中的 EPP 委托 |
| **Mock** | 本地 Mock / 夹具 / 虚拟时钟 | `tests/perf`、`tests/e2e`、`tests/upgrade` |
| **Real-deps** | 真实外部依赖进程（DB、mTLS、envtest/kind 等），仍可用 Mock 模型 | `make test-store`（PG/MySQL DSN）、`make test-integration` |
| **Real-model** | 真实推理引擎或生产协议后端 | 当前仓库**无**登记结果 |

## 2. 支持矩阵

| 维度 | 声明 | 证据级别 | 关联测试 / 环境 / 版本 | 备注 |
| --- | --- | --- | --- | --- |
| Go 工具链 | 已支持 `go 1.26.0`（见 `go.mod` / Makefile `GO_VERSION`） | Mock | `make check`、`make test-perf`；`runtime.Version()` 写入报告 | 以本机 `go version` 为准 |
| Admin API | 已支持当前仓库 `api/admin/v1` 契约路径 | Mock | `make test-e2e`、`tests/e2e/configured_gateway_test.go` | 假 Token `test-token` |
| Sync / Plan | 已支持计划编译、发布、入流门禁 | Mock | `make test-e2e`；Plan digest 契约见 `tests/contracts` | 单机 SQLite |
| 插件载体 · builtin | 已支持 | Mock | `make test-e2e`、`tests/e2e/full` | 默认 L1 weighted / L2 healthy |
| 插件载体 · WASM (wazero) | Score 载体路径已测；**非**完整 Admin→HTTP 网关挂载声明 | Mock | `tests/perf` `wasm_score`；`tests/e2e/full/carriers_shadow_test.go` | 夹具模块；缺分 ≠ 零分 |
| 插件载体 · 外置 gRPC/UDS | Score 载体路径已测；**非**完整网关 HTTP 路径 | Mock | `tests/perf` `external_rpc_score`；carriers shadow | 本地 UDS + 假 VersionID |
| 插件载体 · CEL | Shadow Score 已测 | Mock | `tests/e2e/full/carriers_shadow_test.go` | 性能套件未单列 CEL |
| 协议方向 · OpenAI Chat JSON/SSE | 已支持（Mock） | Mock | `make test-e2e`、`make test-perf` | 上游为 `cmd/mockopenai` / `mockopenai` 夹具 |
| 协议方向 · 其他 | 以契约向量为准；勿外推生产引擎 | Mock / Design | `tests/contracts`、协议文档 | 见 inference-protocol |
| 引擎兼容 | **不**从 Mock 推断生产引擎版本 | Design | — | 需 Real-model 证据后改行 |
| Store · SQLite | 已支持（单机） | Mock | `make test-e2e`、`make test-store`、`make test-perf` | 非高可用拓扑 |
| Store · PostgreSQL / MySQL | 需配置 DSN 才跑；未配置则 SKIP | Real-deps（可选） | `INFERBRAID_TEST_POSTGRES_DSN` / `INFERBRAID_TEST_MYSQL_DSN` + `make test-store` | 无 DSN ≠ 已支持声明 |
| Kubernetes / Operator | 独立模块门禁；Core 不引入 `client-go` | Mock / Real-deps | `make test-operator`、`make test-k8s-e2e`（有实现时） | Operator 交付节奏见计划 |
| Gateway API 翻译 | **未支持**（O-03 延后） | Design | — | 禁止宣称兼容 |
| EPP / `ext_proc` | **未支持**（O-03 延后） | Design | — | 禁止与外置 L2 RPC 混称 |
| 摘流 · L7 barrier + handoff | Mock 实测（HTTP/2/h2c） | Mock | `make test-upgrade`、`tests/perf` mixed 复用 drain 夹具 | 见 upgrade-contract |
| 摘流 · isolated / 强制取消 | 已区分计数；不计无损 | Mock | `tests/upgrade` | SIGTERM / 失联 ≠ 无损 |
| 纯代理 `--upstream` | 演示路径已测 | Mock | `tests/perf` `pure_proxy`、`tests/e2e/gateway_test.go` | **不**验证插件/发布管线 |
| 默认 L1/L2 配置网关 | 已测 | Mock | `tests/perf` `default_l1_l2`、configured E2E | example.com / 假密钥 |
| 性能基线数字 | 仅报告机有效 | Mock | `tests/perf/out/PERF_REPORT.md` | 禁止未经测量写入 README |

## 3. 开源卫生

- 文档与样例使用通用名、`example.com` / `*.example.test`、假密钥与 Mock。
- 不提交真实凭证、私有服务地址、生产载荷或组织内部部署细节。
- 设计文档（`docs/inferbraid-*.md`）中的目标能力 ≠ 上表「已支持」。
- 可运行示例须能在独立环境从零安装、运行与清理（见 `examples/`）。

## 4. 运维说明（设计 vs 实测）

| 主题 | 设计参考 | 当前实测边界 |
| --- | --- | --- |
| 滚动升级与摘流 | [升级契约](inferbraid-upgrade-contract.md)、`deploy/upgrade/` | `make test-upgrade`（Mock L7/h2c + 共享 SQLite） |
| 性能与混压 | [开发指南 · 验收](inferbraid-development-guide.md) 性能行 | `make test-perf`；RefreshAhead 预算见报告 Renewal 节 |
| 插件载体 | [插件手册](inferbraid-plugin-development.md) | Shadow + Score 微基准；完整热挂载矩阵未宣称 |
| Gateway API / EPP | [插件契约 §4](inferbraid-plugin-contract.md) | **延后 / 未支持** |

刷新提前量（RefreshAhead）须覆盖：续期尾延迟（P99）+ 切换重试 + 安全余量；不满足时不得对外声明该续期 SLO。测量见 `tests/perf` `renewal_lead`。
