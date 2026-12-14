# 推理网关迭代方案

[English](iterations.md) | 简体中文

目标是让应用通过稳定的模型名访问多种推理服务，让运营方能独立发布和回滚策略插件。以下均为拟议任务，编号表示依赖顺序，不承诺版本或日期。已支持能力见[功能矩阵](features.zh-CN.md)。

**下一轮只交付 I0 和 I1。** 在 Linux 合并模式，用两个本地模拟上游和独立进程插件，演示一次完整的安装、挂载、发布、推理、升级与回滚。沿用本地 gRPC Unix socket。拆分部署单独验收。暂缓新运行时、插件市场、更多数据库和大规模控制台改版。

## I0 · 先让调度结果可信

每项先提交能复现问题的回归测试，再改实现。D1 已在评审期间用临时测试复现，其余项需补永久用例验证。

| 编号 | 改动范围 | 验收用例 |
| --- | --- | --- |
| D1 · P1 | [内置 Pick](../internal/plugins/builtin/l2/pick/pick.go) 在 Explain 和 Shadow 下只读。保留 Live 的在途惩罚及清理 | highest 模式，A/B 评分 1/0.98，惩罚 0.05。固定输入连续解释 100 次均选 A。在途计数不变。并发真实请求仍能触发惩罚，成功、取消和失败后恢复基线 |
| D2 · P1 | [Explain 入口](../internal/app/explain.go) 按 namespace 精确查找 Entry、默认模型和 Route。[诊断流程](../internal/dataplane/pipeline/diagnostics.go) 按同一 namespace 匹配池和阶段 | default 与 team-a 使用同名 Entry、Route、Pool 和不同副本。明确指定、缺省模型、目标不存在分别验证。显式指定的 namespace 无匹配时返回未找到 |
| D3 · P1 | D1、D2 后提取[线上内核](../internal/dataplane/pipeline/kernel.go)与诊断共用的候选过滤、评分聚合和结果校验。模式决定哪些阶段允许执行 | 固定快照、输入和随机种子，对比可执行的内置阶段。必选评分为空时一致失败，可选评分为空时一致跳过。不能执行的外置阶段标记 unsupported，不能把部分结果当作最终选点。诊断的外部 RPC、租约和上游调用均为零 |
| D4 · P2 | [编译器](../internal/control/compiler/compiler.go)与[加权选择器](../internal/plugins/builtin/l1/weighted/weighted.go)统一权重范围。累计值和取样空间均用足够宽的整数，记录哈希变更对流量分布的影响 | 覆盖负数、全零、零权重备用池，以及总和为 2³² 和 2³²+1 的多个合法 int32 权重。无 panic、无截断，固定样本验证各正权重池可达 |
| D5 · P2 | 将 [gRPC 对端身份读取](../internal/plugins/runtime/grpc/identity.go)按平台拆分。Linux 保持原有校验，缺少等价能力的平台明确拒绝相应挂载 | macOS 编译 Core 并运行通用测试，Linux 运行真实 socket 契约测试。保留 Linux 为发布目标 |

## I1 · 让第三方独立交付插件

D1–D3 完成后接入真实网关。W1 与 W2 可在 W0 后并行。W3 贯穿开发并负责最终验收。

### W0 · 先固定宿主契约

- 对照 [Protobuf](../api/plugin/v1/plugin.proto)、[Go SPI](../sdk/go/plugin/)、[开放阶段清单](../internal/plugins/capabilities/external.go)逐项列出挂载位置、输入白名单、权限、超时、失败策略和版本要求。当前五个路由阶段保持兼容。Observer 和 RequestAdmit 的 RPC 仍为预留。
- 同步编译器、Prepare、运行时及管理端表单。按挂载授权，未知必需能力或版本不匹配时拒绝准备，旧版本继续服务。为同一插件版本的两个不同配置验证隔离。
- 每个新增阶段独立开放。契约、宿主、示例、负向测试齐全后才更新支持状态。保留已删除的 Protobuf 字段编号和名称。

### W1 · 外置 Observer 与 usage-exporter

- 复用[内置观察器](../internal/plugins/builtin/observer/)的终态语义。每个逻辑请求产生一个终态事件，尝试事件独立标识。限定事件大小、队列容量、批量、超时和退出等待时间。按挂载隔离队列，满时丢弃并计数。
- 为 ConsumeEvents 定义版本化字段。包含请求标识、版本、模型、池、副本、结果、耗时、适用时的首 Token 延迟及上游报告的用量。缺失、部分、零和不适用分别测试。禁止原始正文、凭证和任意 attrs。调用方标识需单独授权并脱敏。
- 校验 EventAck 的计数非负且总和与批量一致。区分本地丢弃、插件丢弃、超时和无效确认。首版不重投确认不明的批次，不承诺持久交付。定价和计费留给下游。
- 验收覆盖 JSON、SSE、客户端取消、上游失败和跨池切换。阻塞一个消费者直到队列溢出，确认另一个消费者继续工作、队列不越界、请求无需等待消费确认，且没有重复推理。

### W2 · 外置 RequestAdmit 与 redis-rate-limit

- 首版实现按 namespace 和受信 subject 的 RPM、并发上限。通过独立插件连接测试 Redis。禁止 Core 直接依赖 Redis。TPM 待明确估算输入、预留和实际用量结算契约后再开放。
- 认证授权后、选池前，每个逻辑请求对每个挂载执行一次。幂等键跨尝试保持稳定，区分请求、池和副本租约。拒绝返回 429，必选插件不可用返回 503，两者上游调用均为零。
- 定义租约到期、续约失败、幂等释放和超时结果未知时的回收策略。长流跨版本升级时由旧实例完成续租和释放。取消、断流、正常结束均验证并发名额回收，RPM 配额不得因结束而退回。
- 设置并发上限为 1，保持首条 SSE，第二条应拒绝。取消首条后第三条成功。模拟发送前安全切池，断言准入一次。发送状态不明或下游已提交时不得重放推理。

### W3 · 开发者工具与交付演示

在独立 Go 模块中仅依赖公开契约，新增两个[示例](../examples/plugins/)。先提供脚本，再按使用反馈增加 CLI。下列为拟议命令。

| 命令 | 验收 |
| --- | --- |
| `inferbraid plugin init` | 生成可编译的最小插件、示例配置和契约测试 |
| `inferbraid plugin validate` / `test` | 校验 Describe、ValidateConfig、超时、取消和非法返回，失败时退出码非零 |
| `inferbraid plugin inspect` / `list` | 区分已安装、已声明、已挂载与实际生效版本，展示阶段及脱敏错误 |

按[插件指南](plugins.zh-CN.md)安装 v1、发布、保留一条长流、升级 v2、发起新请求、结束旧流，再以新 revision 回滚。记录每次请求对应的插件版本、租约和事件数。验证失败的 Prepare 不改变流量，回滚不恢复撤销项。全程无需重编网关。

## 后续里程碑

| 顺序 | 进入条件与范围 | 退出证据 |
| --- | --- | --- |
| I2 · 多协议 | I1 通过后，逐个验证[现有适配器](../internal/plugins/builtin/protocol/)，先 Embeddings、Anthropic Messages，再无状态 Responses、Rerank 和 Gemini。后续评估图像、音频与有状态会话 | 每个操作列出入口、上游、是否转换、流式和能力限制。测试批量向量顺序、工具调用、结构化输出、流结束、取消和用量。无法保真转换时明确拒绝，零上游调用。Chat JSON/SSE 回归通过 |
| I3 · 智能调度 | I1 后可与 I2 并行。先接入 vLLM、SGLang 的真实[运行信号](../internal/dataplane/signals/)。L1 开放受限 Select，比较成本、延迟、容量策略。L2 依次评估队列、GPU、KV、前缀和会话亲和 | 比较加权基线与新策略。记录信号过期、缺失和实例换代时的回退。缓存提示须有类型、权限、长度及 namespace 边界。分离式预填充与解码另行验证执行器、取消和资源清理 |
| I4 · 治理与运维 | 复用 I1 契约，依次评估外置认证、授权、请求与响应变换。再评估分布式配额、追踪、健康与熔断、拆分模式诊断 | 必需策略失败时拒绝请求。变换后复核目标、能力和缓冲上限。控制台能定位生效版本、阶段耗时、拒绝与丢弃原因。Operator、Gateway API 与 EPP 独立验收 |

## 每轮如何验收

- 每个工作包提交变更版本、拓扑、脱敏配置、复现命令、预期与实测结果、失败及跳过项。Go 变更执行 `make check`，网关行为执行 `make test-e2e`，并发、生命周期或取消执行 `make race`。契约变更执行 `make check-api` 和 `make test-contract`。控制台变更执行 `make test-dashboard`。
- 网关测试使用真实发布链路和本地模拟模型，保存请求结果与上游计数。拆分模式另跑 `make test-integration-pg`，升级恢复跑 `make test-upgrade-required`。不以演示模式代替。
- I3 按[性能方案](../tests/perf/README.md)固定硬件、引擎版本、模型、输入输出长度分布、并发和预热。测试前约定通过阈值。报告 TTFT 和 TPOT 的 P50/P95/P99、吞吐、成功率、GPU 利用率与缓存命中率。模拟结果、真实引擎结果和[生产验收](features.zh-CN.md#生产验收)分开记录。
