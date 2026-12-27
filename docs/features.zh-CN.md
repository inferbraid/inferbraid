# 功能与路线图

[English](features.md) | 简体中文

[离线 Core 候选支持范围与生命周期](core-candidate.zh-CN.md)

本页列出当前可用的功能和后续方向。**已实现**以表格所述范围为准；**实验性**表示已有部分实现，但还未纳入 Core 正式支持范围；**规划中**不代表承诺交付时间。

[Admin 范围授权、执行证据与插件影响](admin-evidence.zh-CN.md)

[治理评估与投递计数器](governance-evaluation.zh-CN.md)

## 当前可用

| 功能 | 状态 | 可以做什么 |
| --- | --- | --- |
| AI 推理网关 | 已实现 | 提供 OpenAI 兼容的 Chat（JSON 和 SSE 流式响应）及模型列表。切换后端模型或供应商时，对外模型名可保持不变。 |
| 两级模型路由 | 已实现 | 先选服务池，再为自托管池选副本。支持静态或动态发现副本，也可接入第三方 HTTPS 模型 API。 |
| 外置插件来源 | 限定实现 | 同架构 Linux 静态 ELF，独立部署审批、签名清单及连接固定。无证明仅限显式隔离开发。见[迁移步骤](plugins.zh-CN.md#部署审批与迁移)。 |
| 可插拔路由 | 已实现 | 组合内置策略，或通过本地 gRPC socket 接入自定义的池匹配、过滤与选池，副本过滤、评分与选点。见[插件开发指南](plugins.zh-CN.md)。 |
| 访问与凭证 | 已实现 | 设定调用方 API Key 的访问范围并轮换；独立管理上游凭证，无需重启网关即可撤销上游凭证或插件版本。 |
| OpenAI Embeddings | 模拟验证 | POST `/v1/embeddings`，操作 `openai.embeddings`，入口与池均挂载 `openai-embeddings@builtin`。仅同协议，单条或批量文本、JSON 浮点向量，非流式，上游成功响应上限 4 MiB。恢复输入顺序及公开模型名。不支持 Token 数组和 base64。[网关测试](../tests/e2e/full/embeddings_test.go)。 |
| Anthropic Messages | 模拟验证 | POST `/v1/messages`，操作 `anthropic.messages`，入口与池均挂载 `anthropic-messages@builtin`。仅同协议 JSON/SSE，保留上游响应模型 ID。使用网关 Bearer 认证和 `Anthropic-Version: 2023-06-01`。按需声明 `streaming`、`tools`、`tool_stream` 和 `structured_output`。不支持 beta 请求头、Chat 转换及多输出。[网关测试](../tests/e2e/full/messages_test.go)。 |
| Gemini 文本 | 模拟验证 | 原生 [generateContent](https://ai.google.dev/api/generate-content) 和 `streamGenerateContent?alt=sse`，路径前缀 `/v1beta/models/{model}:`。两端使用 `gemini@builtin`，操作 `gemini.generateContent`。仅内联文本，模型映射替换路径段。拒绝查询密钥、媒体、工具和缓存上下文。使用支持宿主管理认证的兼容服务。[测试](../tests/e2e/full/gemini_test.go)。 |
| Rerank | 模拟验证 | POST `/v1/rerank`，操作 `rerank.v1`，两端挂载 `rerank@builtin`。仅文本和 JSON，上游成功响应上限 4 MiB，返回 `top_n` 条结果（默认全部）。保留排名和原文档索引，提交响应前拒绝重复、缺分或越界结果。Token 用量不适用。[测试](../tests/e2e/full/rerank_test.go)。 |
| 无状态 Responses | 模拟验证 | POST `/v1/responses`，操作 `openai.responses`，两端挂载 `openai-responses@builtin`。仅内联文本和显式 `store:false`，支持 JSON 和 SSE。拒绝历史引用、会话、后台执行和托管工具。函数工具和结构化输出须声明能力。[测试](../tests/e2e/full/responses_test.go)。 |
| 外置准入与观察插件 | 已实现 | 通过本地 gRPC 挂载第三方 RequestAdmit（按调用方做 RPM / 并发限制，计数器放在插件自有的 Redis 等存储，Core 不依赖 Redis）与 Observer（异步、有界、尽力而为地投递版本化用量事件）。拒绝返回 429 且零上游调用，必需插件缺失时失败关闭返回 503。 |
| 配置管理与运维 | 已实现 | 通过内置 Dashboard 管理配置和查看状态，使用 Dashboard、CLI 或 Admin REST 确认发布和回滚。合并模式支持路由解释（Explain）。 |
| 可用性与生命周期 | 已实现 | 发布版本化计划，在可安全重试时跨池切换，并对待替换实例摘流。能否无损摘流取决于入口配置。 |
| 引擎信号 | 模拟验证 | 静态自托管池的 `metricsCollectors` 仅挂载一个默认配置的 `vllm@builtin` 或 `sglang@builtin`。每 5 秒采集端点同源 `/metrics`，禁止重定向，最多 4 MiB。可选 L2 Score `engine-load@builtin` 支持 `{"metric":"queue"}`、`kv_usage` 或 `prefix_ratio`。任一候选缺失、过期（15 秒）或换代即跳过该评分。GPU 缓存占用、聚合前缀命中率不能证明 GPU 利用率或单请求缓存命中。[模拟网关测试](../tests/e2e/full/engine_load_test.go) · [队列对照](engine-comparison.zh-CN.md)。 |
| GPU 和会话偏好 | 模拟验证 | `engine-load@builtin` 的 `gpu_percent` 使用同源单条 `DCGM_FI_DEV_GPU_UTIL`（0–100），多设备序列立即撤销对应端点代次的旧 GPU 值，直到所有候选恢复新鲜单序列才重新评分。可选 L2 Score `session-sticky@builtin` 仅允许 `{"sessionHeader":"X-InferBraid-Session"}`。评分插件只收到按命名空间、主体和路由隔离的摘要。忽略缺失、重复、凭证、不可打印或超过 128 字节的提示。会话亲和不授予状态所有权。 Admin Explain 没有在线会话摘要，会标记 `affinity_hint_absent`，选中端点可能与在线请求不同。 |
| 可观测性与用量 | 已实现 | 查看指标和脱敏事件，收集上游报告的 Token 用量。Core 不做计费。 |
| Dashboard 运维控制台 | 已实现 | 使用内嵌控制台的观测 / 接入 / 配置 / 运维四个分区、Schema 驱动的插件表单、厂商预设、上游测活与模型同步、发布历史与回滚、撤销管理；提供中英文界面和浅色 / 深色 / 跟随系统主题。 |
| 内置请求遥测 | 已实现（可选开启） | 显式传入 `--enable-telemetry` 后，宿主持有的 `telemetry@builtin` 观察者将受大小限制的脱敏终态请求事实写入独立存储；Overview、请求日志与调用方 Key 统计均为只读 Admin API。默认关闭，外置观察者不会填充这些查询。Core 仍不做计费。 |
| 交互式调试 | 已实现 | 在抽屉中查看脱敏请求日志、路由与权威用量；在调试台发送流式或非流式请求；从模型目录复制模型对应的接入代码。 |
| 部署 | 已实现 | 用 Linux 二进制或 OCI 镜像启动 SQLite 单机部署，也可用 PostgreSQL 和 mTLS 拆分控制面和数据面。见[快速部署](quickstart.zh-CN.md)。 |

引擎采集每池最多 512 个静态端点，一页覆盖，8 路并发，单端点超时 1 秒，整轮 I/O 预算 4 秒。成功抓取后立即撤销缺失或重复的规范化序列（含别名）。抓取失败仅沿用原有效期。

### OpenAI Chat 响应处理

以下规则适用于 `openai.chat` 标准 HTTP 代理。独立 `PlanExecutor` 和其他协议各自处理响应。

- **流式请求。** 对于 `stream: true`，主池和备池都应声明 `capabilities.streaming: "true"`。实际选中池的 `openai-chat@builtin` 配置 `includeStreamUsage: true` 只在客户端省略时补入 `stream_options.include_usage: true`。客户端显式传入的值优先，包括 `false`。实际用量取决于上游报告。
- **响应模式。** 流式请求成功时应返回 SSE，非流式请求应返回 JSON。模式错配时，网关在提交响应前返回 502。上游 HTTP 错误保留原状态码和正文。代理可协商并解压 gzip，成功响应使用不支持的内容编码时返回 502。
- **非流式 JSON。** 代理最多预读解压后的 4 MiB 加 1 字节。正文不超过 4 MiB 时，先校验单个完整 JSON 对象，再转发。空体、格式错误或截断返回 502。超过该预算时，无论是否已知正文长度，代理均以有限缓冲透传，跳过完整 JSON 校验。即使正文包含 Token 计数，用量也记为 `missing`。
- **时限和失败。** 对于 JSON，`--first-content-timeout` 限制等到上游首批正文字节的时间，仅收到响应头不算。后续读取使用 `--request-timeout` 的剩余时间。提交响应前超时返回 504。提交后发生读取错误或超时，网关中断响应并记录失败，不重放推理请求。

[响应与路由测试](../internal/dataplane/httpserver/chat_contract_test.go) · [大小与时限测试](../internal/dataplane/httpserver/chat_json_budget_test.go) · [压缩与流式测试](../internal/dataplane/httpserver/stream_terminal_test.go)

### 观察器投递上限

每个 HTTP 服务实例支持同时活跃的 12 个插件挂载 ID，另为宿主预留 4 个独立位置。每个目标有 4 个执行槽和 28 个先进先出等待槽，全局最多执行 64 条、等待 448 条。每槽按 8 KiB 预留有界输入文本，含关联 ID 和失败记录。每目标 256 KiB，全局 4 MiB。此预算不含运行时快照、编码输出、插件内存和传输缓冲。

队满、目标超限或事件过大时宿主直接丢弃，不等待空位。同挂载不同版本共享额度，每条任务保留原运行时直至回调返回，目标空闲后立即移除。出队开始计算两秒投递期限。取消后仍须等本地回调返回才释放执行槽，远端进程可能在 RPC 取消后继续运行。关机先停止入口并等待请求处理结束，再等待投递排空。取消等待不能证明已排空。

排空后每个事件与目标的组合只计一次，分别计入宿主丢弃、接受、插件丢弃、无效确认、超时或其他错误。逾期返回计入超时，结果不明不重投。

### v1 外置插件迁移

协议字段编号与计划格式不变。升级 DP 前，逐项检查插件对旧属性表和终态事件的依赖。先升级插件，用相同合成请求验证新旧宿主，再排空旧宿主。混跑时旧宿主仍可能外发额外字段。配置、标识符与能力标签不得存放敏感数据。必需输入不受支持时停止上线，禁止静默改用匿名或默认配额桶。

- 只有 RequestAdmit 接收认证后的主体 ID、认证域（各不超过 256 个 UTF-8 字节，禁用 NUL、CR、LF）及可信 Auth 可选的 `tier`，后者须匹配 `[A-Za-z0-9_.-]{1,64}`。身份或等级非法时在 RPC 前拒绝。禁止映射凭据或客户端可控标签。租约回调保留原租约身份。
- Match 和两级 Filter 的候选只带 ID 与代次。Select 仅增加十进制 uint32 的 `cost_units`、`latency_ms`、`capacity`（1 至 10 位，规范化输出）。Score 不接收候选属性。只有 Pick 接收聚合分数和端点 `pd_role`（`prefill`、`decode`）。未知或非法提示省略。自定义角色迁移到上述值，或在选点示例中显式指定端点 ID。沿用 gRPC 消息 4 MiB 上限。
- 入口观察者只接收宿主生成的关联 ID、有界路由与结果摘要、耗时和上游报告的用量，不接收主体、任意属性、原始头、凭据或正文。主体统计通过授权宿主遥测查询。RPC 错误仅保留宿主分类，移除对端消息。放量前复测拒绝、超时和部分用量。

推理响应在首次写入前附带宿主随机生成的 `X-Request-ID`，覆盖错误、未匹配路由和 SSE。ID 不授予查询权限。宿主可选的内部缓冲区分别记录固定版本的执行、接收者和传输证据。调度可能在工作线程返回前超时。缺失的记录或版本保持未知。缓冲区超限即丢弃，不保证持久交付。

[Node SDK 与代理验证](../examples/node/README.zh-CN.md)覆盖本地已发布 Chat 入口。Dashboard 执行与影响查询需兼容的 Admin 支持。

### Admin 发布可见范围

`GET /admin/v1/capabilities` 返回短时有效、不可缓存的当前授权视图。除 `telemetry.overview`、`telemetry.logs`、`telemetry.executions`、`telemetry.callerKeyStats`、`observer.export` 外，功能键使用动作名。缺少功能键不授予权限，空范围列表需配合全域标志判断。查询能力指内置读取接口，来源版本标识该接口的契约版本。缺少证据时，实际应用、时间覆盖、水位和丢弃数返回 null。持有 `telemetry.export` 的调用者只能看到 `observer.export` 在本组授权域中的状态。经核验的已提交计划中，入口匹配且版本固定的外置 ConsumeEvents 挂载证明已启用，当前匹配的有效准入证明已应用。两者均不证明投递、落库或本地可查。每次请求均重新鉴权。

持有组级 `status.read` 时可查询 `GET /admin/v1/release-groups/{group}/status`。组内至少有一个成员，且所有当前会话均已应用相同的提交版本与计划摘要、准入有效时，顶层 `converged` 才为 true。明确未收敛时返回 false。字段缺失表示未知，包括会话过期或本 CP 无法验证会话。全局状态仍需全局权限。

发布详情、创建和重放省略逐实例记录。拆分状态、诊断和发布组状态以 `memberSummary` 返回聚合数。已应用要求匹配已提交版本和摘要，已准入还须就绪且准入同一版本。缺失证据不能当作零。绑定的 Operator 核对组、提交版本和摘要，并要求 `admission` 中准入数与已应用数相等且大于零。原始会话证据仅用于受控验收。历史列表和详情仅投影允许读取的选择项。预览保留 v1 结构，去除执行数据，摘要指向内部候选。投影和历史分页均不能证明完整性。服务端核对持久化基线、新编译的候选、历史目标及其隐式依赖。回滚需同时拥有 `releases.create` 和 `release.rollback`，以新 revision 复现已提交计划。不可变副本缺失时拒绝替换。机器凭据不能访问能力视图、预览、历史列表或回滚。

人工发布和回滚须在预览时固定 requestId，确认时原样提交输入和签发进程的 `previewRef`。CLI、Admin API 和 Dashboard 均已接入。Dashboard 固定链接绑定组和发布 ID，分别展示该次目标、当前期望和本地应用版本，缺证据时显示未知。响应丢失时按组和 requestId 调用 `GET /admin/v1/release-requests`，得到发布 ID 后查详情。独占写者可通过 `GET /admin/v1/release-inventory` 查询登记清单，按写者代次提交非空完整批次并显式列出移除项。草稿仍受保护，Operator 已接入该清单。详见 [Admin 契约](../api/admin/v1/README.md)。

准备 Go 1.26.12 和 Docker，在 `dashboard/` 下执行 `npm ci`，再从仓库根目录执行 `bash scripts/test-a2-functional.sh`。Redis 夹具保持同一条流跨越准备失败和恢复。两个仓外独立构建的评分器对同一组端点评分，内置 Pick 取最高分。两慢一快观察端与宿主遥测在流结束前联验，随后结束流并回滚。评分故障、撤销和 Dashboard 分项运行，未覆盖多 DP 部署或真实浏览器会话。

### 拆分网关准入（Beta.1，实验性）

只允许已验证的 CP/DP 组合接流。[旧版本实测](https://github.com/inferbraid/inferbraid/blob/b5258caf03a29ffbcece1b1db4df13873a65a49d/tests/upgrade/mixed.zh-CN.md)中，`ecf18551` 和 `e663c553` 双向均能同步，两个方向均禁止混版接流。升级前先隔离旧 DP 的所有入口并排空，升级 CP 和 DP 后逐台取得新会话、权威撤销刷新和准入证明再开放。回退执行相同步骤，不得复用旧授权。

已有状态的拆分 CP 每次重启均须[一次性冷启动见证](split-recovery.zh-CN.md)。缺证时 Admin 就绪和控制交换返回 503。

`hello.capabilities` 中的 `split-ingress@v1` 只用于兼容性筛选。缺少标识的会话可同步，但不能取得新准入或计入已准入成员。替换会话保留排空所需的准入代次，须重新核准。同步响应可选字段 `admission` 包含准入授权和发布组撤销水位。新拆分 DP 缺证时以 HTTP 503 拒绝推理。CP 就绪、同步成功和准入计数均不能证明入口隔离或实际接流。合并模式不启用此屏障。

每次请求均在本地核对会话、准入代次、已应用版本及摘要和水位，覆盖旧连接新流和静态密钥。入口授权从本地发起同步起最长 30 秒，独立的权威撤销证明从本地发起刷新起最长 5 秒，心跳和推送均不能续期。会话丢失即停止新准入。授权持续有效时在途请求可完成。恢复需取得当前准入授权且视图新鲜、已追平。准入中断前的排队请求不能在恢复后继续发送。

拆分宿主在发送前再次检查，按撤销证明、CallerKey 证明、密钥有效期和已确认租约中最早的适用期限提前取消。实验预留 200 毫秒时钟误差、2 秒停止时间和 25 毫秒定时器调度时间。证明在 t0 + 4.9 秒到期时，定时器目标为 t0 + 2.675 秒。租约剩余时间须大于 2.225 秒。等待续租不能顺延期限，续租失败或结果无效即停止本次尝试。缺少宽限资格证据，常规和紧急撤销均在应用时取消受影响的在途请求。CallerKey 代次变更会取消基于旧集合认证的全部请求。

拆分 HTTP 监听器最多允许 64 个并发请求，写超时最长 5 秒，保留更低配置。标准 SSE 代理每流最多暂存 1 MiB 待发帧数据，每监听器合计最多 64 MiB，不含用量采集、运行时开销和传输缓冲。运行 `go test -race ./internal/app -run '^TestSplitIngressStopTimeline$' -v -count=2` 查看合成 t0、宿主调用取消和回环后端退出时间。上述预算假定 CP 可信、账本已追平，尚未证明生产时钟误差和后端停止上界。恢复账本时效、L7 隔离及 Redis 租约对账仍需部署实证。

## 路线图

[迭代方案](iterations.zh-CN.md)列出了任务顺序、依赖和验收用例。当前支持范围以上表为准。

| 功能方向 | 状态 | 计划 |
| --- | --- | --- |
| 更多模型 API 与有状态推理 | 实验性 | 从 Chat 扩展至有状态的 OpenAI Responses 及其他供应商协议。 |
| 分离式模型服务 | 实验性 | 在实际网关路径支持 Prefill/Decode 分离执行。 |
| 缓存与会话感知路由 | 规划中 | 增加副本调度策略和按权限开放的路由信号。 |
| 更开放的插件生态 | 实验性 / 规划中 | 当前外置 gRPC 阶段为 PluginInfo、L1 RequestAdmit/Match/Filter/Select、L2 Filter/Score/Pick 与 Observer ConsumeEvents。继续探索 WASM、CEL 和远程 gRPC；宿主契约就绪后再开放认证、变换与其余准入阶段。 |
| 更多管理与存储选项 | 实验性 / 规划中 | MySQL 仍处于实验阶段。PostgreSQL 遥测适配器为实验性，尚无生产验收证据。Admin gRPC 与拆分模式的路由解释仍在规划，预留 RPC 不提供服务。 |
| Kubernetes Operator | 实验性 | 首次绑定要求 `default` 命名空间和所服务的发布组为空，由单一写者独占。停用令牌仍保留保护。禁止删除草稿或发布部分批次。缺少所有权证明的旧 CRD 数据会阻止发布，需迁移。转管仅有内部维护接口，Operator 已接入该清单。独立的 [Operator](../operator/) 模块可通过 Admin 同步受支持的 Kubernetes 资源。它不在 Core 发布产物中。真实集群检查 `make test-k8s-e2e` 是可选预览，不是 tag 发布门禁。 |
| Gateway API 与 EPP | 规划中 | 对接 Kubernetes Gateway API，并支持委托选点。 |

## 生产验收

[部署指南](../deploy/core/README.md)说明生产配置与升级边界。上线前，用实际模型后端、入口和负载运行[生产候选验收](../tests/perf/README.md#production-candidate-workload)。制品发布和 Mock 测试通过不能证明生产 SLO。
