# 功能与路线图

[English](features.md) | 简体中文

**已实现**表示在该行所列范围内有可运行的路径。**实验性**表示已有实现或契约，但不在 Core 当前正式发布范围。**规划中**不是交付日期承诺。验证方式说明如何检查功能，不代表已认证所有部署拓扑或模型。

| 领域 | 功能 | 状态 | 范围与验证 |
| --- | --- | --- | --- |
| 推理 | OpenAI Chat JSON、SSE 和模型列表 | 已实现 | 支持稳定的公开模型名和上游模型名映射。[网关端到端测试](../tests/e2e/)和示例使用 Mock 模型。 |
| 路由 | L1 选池与跨池故障转移 | 已实现 | 支持按权重和阶段策略选池。只有发送证据允许时才能回退，可能已发送时不重放。见[路由端到端测试](../tests/e2e/full/)。 |
| 路由 | 自托管池内 L2 选副本 | 已实现 | 仅在已授权候选中筛选、评分和选点。见[路由端到端测试](../tests/e2e/full/)。 |
| 路由 | 外部模型 API | 已实现 | 每个外部池必须且只能配置一个静态 HTTPS 端点，不使用 L2 或动态发现。跨池故障转移通过 L1 配置。 |
| 路由 | 动态端点发现 | 已实现 | 会话绑定、写入主体授权和本地保鲜校验。视图过期或无端点不访问上游。见[发现端到端测试](../tests/e2e/dynamic_discovery_test.go)。 |
| 路由 | Prefill/Decode 分离执行 | 实验性 | 有类型化计划和执行器；公开 HTTP 网关不会调度这类计划。 |
| 路由 | 缓存感知与高级副本策略 | 规划中 | 在保留候选和发送校验的前提下扩展 L2。 |
| 插件 | 内置插件阶段 | 已实现 | 类型化阶段、版本固定、阶段授权和宿主传输。以运行时目录中的可发布状态为准。 |
| 插件 | Unix socket 上的第三方 Protobuf 插件 | 已实现 | L1 `Match`、`Filter` 和 L2 `Filter`、`Score`。见[开发指南](plugins.zh-CN.md)和[评分插件示例](../examples/plugins/l2-score-grpc/)。 |
| 插件 | 外置认证、准入、租约、变换和观察器 | 规划中 | 全插件化是架构目标；新阶段须有宿主调用点、权限模型和完整发布链路验证。 |
| 插件 | WASM/CEL 与远程 gRPC | 实验性 | WASM/CEL 有夹具覆盖；这些载体和远程 TCP 均未开放用于公开网关发布。 |
| 访问 | Admin、调用方与上游凭证 | 已实现 | 三类信任域分离，支持授权作用域，由宿主注入上游凭证。合并模式 Admin 默认仅监听回环。 |
| 访问 | CallerKey 范围、过期、轮换与热同步 | 已实现 | 更新省略字段保留原限制。数据面视图须由 Store 刷新，过期后拒绝依赖该视图的认证。升级时使用匹配的 CP/DP 版本。 |
| 访问 | 固定版本软撤销与硬撤销 | 已实现 | 插件及上游凭证撤销阻断新使用、新发布及回滚；数据面收到硬撤销后取消已登记的本地工作。见[撤销端到端测试](../tests/e2e/revocations_test.go)。 |
| 发布 | 草稿、预览、发布与回滚 | 已实现 | 区分预热、提交、应用、入流和收敛。见[架构指南](architecture.zh-CN.md)。 |
| 管理 | Admin REST、CLI、嵌入式 Dashboard | 已实现 | 管理和发布无需直连 Store。Explain 仅在合并模式使用本地已应用的运行时。 |
| 管理 | 拆分 Explain 与 Admin gRPC | 规划中 | CP 的发布记录不能代表正在服务的 DP 路由视图。Admin gRPC 契约保留，但未提供服务。 |
| 协议 | 有状态 OpenAI Responses 与其他厂商适配器 | 实验性 | 已有契约或适配器，不表示可发布。Responses 需要共享状态所有权才能启用路由。 |
| 观测 | 有界事件、指标与上游 Token 用量 | 已实现 | 异步脱敏事件、显式丢弃计数和上游报告用量。Core 不定价、不计费，不承诺事件持久投递。 |
| 部署 | Linux 二进制、OCI 镜像、单机 SQLite | 已实现 | [快速部署](quickstart.zh-CN.md)包含安装与首个模型发布。单节点不提供高可用。 |
| 部署 | 拆分 CP/DP、mTLS 与 PostgreSQL | 已实现 | [部署说明](../deploy/core/README.md)解释证书身份和会话路由。`make test-store-pg`、`make test-integration-pg` 和 `make test-upgrade-required` 使用真实 PostgreSQL 与 Mock 模型验证。 |
| 部署 | MySQL Store | 实验性 | 提供可选真实服务测试，不在必跑的拆分拓扑发版门禁中。 |
| 部署 | Kubernetes CRD 控制器 | 已实现 | [独立 Operator 模块](../operator/)通过 Admin 工作，不依赖 Core 内部实现。`make test-k8s-e2e` 使用一次性 Kubernetes API Server 验证真实网关；目标集群部署须另行验证。 |
| 部署 | Gateway API 和 Endpoint Picker Extension（EPP） | 规划中 | 当前 Core 尚不支持 Gateway API 转换或委托选点。 |
| 可靠性 | 摘流、交接与强制取消计数 | 已实现 | 本地生命周期和恢复门禁区分正常摘流、强制取消和会话丢失。真实 L7 行为取决于部署入口。 |
| 可靠性 | 生产模型、入口、容量及恢复证据 | 规划中 | 按拓扑记录引擎版本、实测上限、摘流、回滚和恢复目标。Mock 结果不能证明生产 SLO。 |
| 交付 | 标签驱动二进制和摘要固定镜像 | 已实现 | 发版前执行 Go、API、Dashboard、PostgreSQL 和恢复检查。匿名下载和拉取由发版工作流另行验证。 |

## 生产验收

- 先确定拓扑。使用持久存储，备份时一并保留 Store 和对应的包装密钥。拆分部署为每个实例配置独立 mTLS 身份，同一会话的控制交换、分片和凭证请求必须到同一个 CP。默认 Kubernetes 清单不是高可用拓扑。
- 启用 `--production`，配置独立管理令牌，Admin、同步和指标仅开放给管理网络。在受信入口终止客户端 TLS，阻断对内部明文监听器的直连。如果通过代理使用 Dashboard，由受信代理覆盖 `X-Forwarded-Proto`。不要使用开发旁路选项。
- CallerKey 有序同步投入使用前升级到匹配的 Core 版本。不要让旧写入端与新控制面并行修改 CallerKey。升级前确认所有已提交的外部池都恰好有一个 HTTPS 端点；在目标拓扑验证恢复、回滚和摘流。
- 用候选制品、真实模型、版本化容量阈值及 HTTP/2 入口运行仓库的 [`production-gate-v1`](../scripts/verify-production-candidate.sh)。按该拓扑的目标填写[阈值配置示例](../tests/perf/testdata/production_gate.example.json)，记录结果。制品发布和本地测试通过不等于生产验收。
