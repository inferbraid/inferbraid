# InferBraid 全架构开发与验收计划

> **执行方式**：按任务 ID 交接给不同开发会话；使用下方的依赖、接口样例、文件归属及验收用例。本文是实施计划，不是当前功能清单。

**目标**：从现有 Go 工程底座交付可配置的单机网关，再完善控制面与数据面拆分、九类插件与四类载体、Operator、CLI、Dashboard、无损维护和生产验证。\
**架构**：Admin 写入声明；控制面（CP）编译并发布版本化计划；数据面（DP）以本地计划、端点和撤销视图执行推理。Operator 独立通过 Admin 同步 Kubernetes，验收推理链路可用 Mock 模型。\
**技术基线**：以 `go.mod` 为准（当前 Go 1.26）、Make、golangci-lint v2、OpenAPI、Protobuf/Buf、SQLite、PostgreSQL/MySQL；Operator 独立 Go 模块。

## 1. 范围和代码基线

- 设计依据：[架构总纲](../../inferbraid-architecture-design.md)、[开发指南](../../inferbraid-development-guide.md)、[组件交接](../../inferbraid-component-development.md)、[插件开发](../../inferbraid-plugin-development.md)、[插件契约](../../inferbraid-plugin-contract.md)、[推理协议](../../inferbraid-inference-protocol.md)、[同步契约](../../inferbraid-control-data-sync.md)、[升级契约](../../inferbraid-upgrade-contract.md)。编码、英文注释及验证规则见 [AGENTS.md](../../../AGENTS.md)。本文细化实现顺序，不另造一套架构。
- **起点**：`serve` 可启动双监听，Admin 可查询，SQLite 有基础事务/CAS，发布协调器与七个插件已有部分实现和单测。`tests/e2e/gateway_test.go` 验证的是 `--upstream` 演示反代，不证明发布、鉴权、调度、实时 SSE 或入流。当前分支 `feat/core-foundation` 尚无首个提交；并行开工应先由协调者将检查过的工作树固定为共同可获取的基线，本文不执行提交。
- **不做**：核心不新增 Tenant、文件热重载、计价/扣费/账单或模型工作负载编排，不加载 Go `.so`。不把平台私有适配、示例租约策略、新供应商或未声明的协议组合扩成核心功能。Operator 属于本计划，但不阻断首个单机里程碑。
- **不可破坏**：`namespace` 是资源与授权作用域，`releaseGroup` 是运行与发布边界。Core 不引入 Kubernetes 客户端，DP 热路径不读 CP/Store。L1 选服务池，L2 只选池内候选；外部池跳过 L2，本地 L2 与 EPP 二选一。凭证明文不进计划、日志或插件投影；真正的 `Usage` 只从上游协议提取。

## 2. 里程碑与并行顺序

| 门槛 | 依赖及可并行工单 | 合并验收 |
| --- | --- | --- |
| **M0 共享契约** | `K-01` 与 `E-01` 可并行；Mock 只按 HTTP 行为开发 | 公共类型、正反例、基线工具链可被独立会话引用 |
| **M1 单机 Core** | `K-01` 后并行 `C-01`、`C-02`、`D-01`、`D-02`、`P-01`；`C-03` 对接 `C-01`、`C-02`；最后 `I-01` 装配 | 不带 `--upstream`，Admin 写草稿 → 发布 → DP 入流 → 鉴权 → L1/L2 → 两个 Mock 池；切换计划、取消和首帧可观测 |
| **M2 分离部署与生产基础** | M1 后按各任务依赖推进 `C-04`、`C-05`、`D-03`、`I-02`、`Q-01` | 两 CP、两 DP、共享 Store、真实 mTLS；版本冲突、绑定接管、撤销、断线恢复和受控回退通过 |
| **M3 平台与插件完整性** | `P-02`～`P-06`、`O-01`～`O-03`、`U-01`、`U-02` 按依赖推进，由 `I-03` 验证完整组合 | 发布时校验插件/协议组合，Operator 通过真实 K8s API 联调，CLI/Dashboard 读出同一发布状态 |
| **M4 滚动升级与开源交付** | `R-01 → R-02`，前置组合见各任务 | L7 屏障、长流排空、状态迁移和性能报告具备复验证据；只声明实测支持的组合 |

上表是产品验收门槛，不是统一开工顺序。各任务的「依赖」指合并验收所需输入；依赖未合入时可用已合入的契约和夹具开发，但不能据此认定真实链路通过。Q-01 可在 K-01 生成配置就绪后开工，不必等 M2。

## 3. M0：共享契约和测试夹具

### K-01 · 公共接口、版本和测试向量

**依赖**：共同工作树基线。**主改**：`api/admin/v1/`、`api/plan/v1/`、`api/sync/v1/`、`api/plugin/v1/`、`api/buf*.yaml`、`sdk/go/{meta,plugin,store}/`、`tests/contracts/`。后续公共接口演进仍由该任务的协调者收口，消费者提交差异和向量。

- [ ] 定义 Admin OpenAPI 与等价 Proto、执行计划 Schema、同步和插件服务及生成配置。Admin 路径和权限逐项对齐[总纲 §6.1](../../inferbraid-architecture-design.md)，为 Go 管理客户端生成公开契约。按类别划分 RPC 而非通用 `Invoke`；删除字段保留编号；登记未知必需/可选能力的处理，提供错误码和空值兼容向量。Admin 逻辑 DTO 同源，但不把声明、CRD、数据库记录直接交给 DP。淘汰重复的手写镜像时保留必要的兼容转换。
- [ ] 固定最小输入输出（下列是 **M1 用例**，正式字段以合入的 Schema 为准）：
  - 输入：`namespace=default`、`releaseGroup=local`；`Entry chat` 绑定数据监听器、入口 Host/路径和 `openai-chat`/`api-key`；`ModelRoute(chat, mock-gpt)` 引用 `pool-a`、`pool-b`；两个 `BackendPool` 声明 `self_hosted`、候选 ID 与代际、静态地址、能力及 `credentialRef` 或显式 `upstreamAuth: none`。初版权重 `100/0`，下一版 `0/100`；`pool-a` 至少有一个健康端点和一个不可选端点。
  - 调用：先经 `/admin/v1/namespaces/default/` 下的资源端点写声明，再以同一依赖输入调用 `/admin/v1/releases/preview`、`/admin/v1/releases`；用发布 ID 查询，轮询到当前 DP 已入流且应用预期 revision 后，以假 Key 调 `POST /v1/chat/completions`（`model=mock-gpt`）。保留一条旧 SSE 再发布第二版，用上游标识、计数及 revision 同时证明切换与固定行为。
  - 输出：以 `(releaseGroup, revision, digest)` 标识 `Plan`，包含 Schema 版本、入口匹配索引、授权路由、已解析的池与静态端点、动态发现绑定引用、阶段挂载、固定插件实现/凭证版本及必需能力。编译读取指定的声明版本，不把未选定的草稿或运行时健康观测混入计划；计划可含静态拓扑，不含动态清单或密钥。`@builtin` 在编译时解析，不是运行时浮动引用。
  - 确定性：规范化字段、键顺序、默认值和摘要编码；摘要不包含自身和发布 ID、墙钟等非计划字段。顺序有语义的阶段不得排序。固定一组输入与目标能力，比较预期 Plan 和摘要；不同 `revision` 作为发布身份单独测试，不能用摘要或普通字符串排序代替权威顺序。
- [ ] 固定 Store 事务读/写、CAS、发布和通知契约；同步向量覆盖 `Hello/HelloAck`、`Prepare/Prepared/Nack`、`Activate/Applied/Drained`、`RequestAdmission/AdmissionGranted`、三类 `Snapshot/Delta/Resync`、`Refresh/RefreshResult`、`Drain/Draining/InstanceDrained` 和 `CredentialDelivery/GetVersions`。字段明确发布 ID、版本/摘要和代际/范围，组归属来自受信身份。Admin `If-Match` 不匹配 `412`，发布基线/幂等冲突 `409`，受理前依赖不兼容 `422`；已受理的失败记录及其他错误按[组件交接契约](../../inferbraid-component-development.md)映射。
- [ ] 冻结 Go SPI 阶段投影、调用上下文、发送证据、租约、真实 `Usage` 和最小 Chat JSON/SSE 事件序列；区分 `allowed_models` 未提供和显式空，区分 Token 零和缺失。给每种载体单独的适用阶段和版本标识；WASM 保持单 `i32` 返回的 Host ABI，CEL 独立环境版本。

**验收**：`go test ./api/... ./sdk/go/... ./tests/contracts/...`。测试向量放 `tests/contracts/testdata/`：`static-chat`（原始声明、Plan、摘要、两次发布、请求与结果）、`invalid`（跨 namespace、匹配冲突、未知必需能力、非法 ACK）、`compat`（旧客户端/新服务和可选字段）。CP 产出和 DP 读取必须使用同一份向量；Buf lint/breaking 和生成检查按第 8 节接入。

### E-01 · Mock、时钟与可重现故障夹具

**依赖**：无公共代码依赖；K-01 提供后补接其向量。**主改**：`internal/testutil/`、`cmd/mockopenai/`、`tests/e2e/support/`。保留现有 Mock CLI 与演示用例。

- [ ] 每个 Mock 有独立实例 ID、请求计数、请求头/取消捕获及主动流写出信号；支持 Chat JSON、多帧 SSE、首帧/终帧屏障、半截中断、上游业务错误及可配 `Usage`。用可控闸门替代固定时延，以虚拟时钟驱动租约和新鲜度测试。
- [ ] 提供临时 SQLite、持有至启动的 loopback `:0` 监听器、每例独立清理、受控进程退出和临时测试证书。模拟断链、消息丢失/乱序或半写只在本地测试夹具中执行；默认不要求真实模型、GPU 或第三方密钥。
- [ ] 为真实存储、K8s、L7 套件共用日志与计数快照格式，失败时保留 revision、收发顺序和请求数，不保留凭证明文。

**验收**：`go test ./internal/testutil/... ./tests/e2e/... -count=20`；首帧夹具可以阻塞终帧，客户端取消能被 Mock 捕获，测试可重复且不依赖固定端口。

## 4. M1：单机 Core 闭环

### C-01 · Admin 声明、编译、预览

**依赖**：K-01。**主改**：`internal/control/admin/`、`internal/control/compiler/`。调用 C-02 发布接口及 C-03 凭证接口，不越权修改它们的存储实现。

- [ ] 实现五类声明 `Entry`、`ModelRoute`、`BackendPool`、`PluginVersion`、`Credential` 的 Admin 路由和 DTO 绑定；Credential 操作委托 C-03。校验 Bearer/mTLS 身份，按 namespace、操作、目标组和依赖授权（编辑、注册、激活、凭证管理、诊断分别授予）。`source` 由服务端记录，更新删除检查版本，分页绑定查询，幂等键限授权范围。REST 和 gRPC 复用一套授权与服务层；M1 先接 REST，分离版 HTTPS/gRPC 由 I-02 接线。
- [ ] 从指定资源版本和目标组入口范围读取依赖闭包，补默认值、展开 `grayRules`/权重/回退等语法糖，拒绝与同阶段显式声明冲突。校验监听器/Host/路径冲突、跨空间引用、目标组权限、模式、能力、池类型、插件/凭证版本和出口条件。区分合法的未闭合草稿与非法的发布候选；未声明的兼容组合不激活。允许不同组发布相同声明的不同版本。
- [ ] 预览只输出差异和定位错误，不写权威状态、分配绑定或运行插件；发布按同一套编译逻辑提交实际解析的版本。补齐状态、脱敏快照与基础诊断入口；完整的无副作用 Explain 由 I-03 集成，不能模拟的阶段明确标记。

**验收**：`go test ./internal/control/admin/... ./internal/control/compiler/...`；草稿更新不改生效指针，`If-Match` 错误不覆盖，跨空间授权/Host 冲突被拒，示例输入生成 K-01 的 Plan。

### C-02 · SQLite 权威发布与进程内同步

**依赖**：K-01。**主改**：`internal/control/store/sqlite/`、`internal/control/release/`、`internal/control/sync/`。

- [ ] 在 SQLite 事务中存入声明版本、不可变计划、候选 `releaseID/baseRevision/digest`、预热期限、门禁成员、确认、当前会话/入流代际、撤销水位和提交记录。事务回调不做网络或插件执行。向当前会话派发候选及已提交视图；状态区分 `Accepted/Validated/Warming/Committed/Converged/Failed/Superseded`，最后一个旧引用释放才是旧计划排空。
- [ ] 提交统一校验基线、期限、撤销及门禁内当前代际的 ACK，原子推进生效指针。每组至多一个 `Warming`；空组可提交；新会话不能仅凭 Hello 自报入流；预热期间不新增入流；同 ID/同内容返回已有记录、同 ID/异内容冲突；同会话重试入流返回原有效代际。
- [ ] 以持久状态恢复同一候选和原期限，不复用过时代际的 ACK。有序换会话仅要求该成员重确认；异常失联或超时使候选失败，但该成员记为 `Unknown` 并阻塞后续预热，直到恢复或收到 R-01 定义的证明。旧会话的 Applied/ACK 不改变当前状态。未收敛时持续协调，允许用新提交替代但不伪造回滚。回滚通过新的 revision，不清除撤销和代际。

**验收**：`go test -race ./internal/control/store/sqlite/... ./internal/control/release/... ./internal/control/sync/...`；使用真实 SQLite 重开数据库验证候选/已提交可恢复；注入预热 NACK、过期、丢失授权响应、并发入流与提交、旧 ACK 与撤销并发。失败前后比较生效指针和成员门禁。

### C-03 · 凭证与紧急撤销

**依赖**：C-01、C-02；公共 SPI 就绪后可先用替身开发。**主改**：`internal/control/credentials/`、`internal/control/revocations/`。SQLite 迁移与同步接线的变更交 C-02 合并。

- [ ] 实现只写的 Credential 内容和不可变版本，使用信封加密落库并注入独立密钥提供者，测试用临时密钥。为 API Key 验证和上游出站凭证使用独立作用域；计划只带版本引用，Admin/诊断/日志只显示脱敏元数据。
- [ ] 实现独立领取服务：绑定可信会话、组、候选/已提交/未排空计划与获配版本，逐版本返回结果；未授权、未获配、已撤销及错代际均拒绝，DP 在预热阶段领取，不在热路径远程取明文。M1 用进程内身份传递，I-02 经独立 mTLS 服务交付。
- [ ] 发布凭证/插件不可变版本的独立撤销；普通推送即时应用，受截止约束的视图以权威一致读和 D-03 的刷新协议续期；硬截止取消关联在途流。回滚或重连不能降低撤销水位。

**验收**：`go test ./internal/control/credentials/... ./internal/control/revocations/...`；测试跨组和错版本领取、缺密钥预热失败、轮换期间旧流仍用固定旧版本、撤销不可被回滚复活；在 DB、计划、错误和抓取的日志中均找不到测试明文。

### D-01 · DP 预热、计划固定与入流

**依赖**：K-01。**主改**：`internal/dataplane/plan/`、`internal/dataplane/sync/`。使用 K-01 的同步夹具，插件预热由 P-01 插入，不直接调用 CP 内部实现。

- [ ] 实现单一当前会话：握手协商 Sync/Plan/能力，校验完整计划及摘要，预热适配器、插件、凭证和必需视图；`Prepare` 不切流，`Activate` 仅接受已提交且不倒退的计划。应用后报告 `Applied`，获匹配的 `AdmissionGranted` 才开放新实例入口；上线实例继续按已生效计划和本地期限服务。
- [ ] 以不可变快照固定请求使用的计划、发现绑定 ID 和插件版本，不固定该绑定后续更新的端点清单。上游失败、取消和切换路径都释放引用；旧版 `Drained` 与实例摘流独立上报。复制或封装已有 Holder 的嵌套 map/slice，防止别名写入破坏当前计划。

**验收**：`go test -race ./internal/dataplane/plan/... ./internal/dataplane/sync/...`；测试未授权请求不进入调度、无效 digest NACK、迟到旧激活无效、切换时新请求使用新版且旧请求固定旧版、最后一个引用结束才允许回收。

### D-02 · 请求内核、传输和 Chat 路径

**依赖**：K-01；用固定 Plan 和假插件独立开发，对接 D-01/P-01。**主改**：`internal/dataplane/{httpserver,pipeline,proxy,transport}/`、`internal/dataplane/attempt/`。

- [ ] 按监听器及规范化 Host/路径匹配入口，精确 Host 优先于通配，再按路径段最长前缀；主认证先于正文路由。按操作、路由、能力和 `allowed_models` 授权，之后一次 `RequestAdmit` → L1 → L2；内核复核 Pool/Endpoint 候选及代际。首期 `by_model` 缺失模型 `400`，未知或不可见模型 `404`；无合规目标 `503`，容量不足 `429`。`by_path`/透传随 P-03 实现，入口内精确规则先于最长前缀，不从正文取 `model`。
- [ ] 用宿主受控传输执行单端点 JSON/SSE；外部池跳过 L2，其 HTTPS 目标仍需验证。先剥离入口前缀，再按池级 `pathRewrite` 生成上游路径。每次尝试（含复用连接）复核最终端点与出口范围，校验后才注入上游凭证；不透传调用方凭证，不启用默认重定向或自动重放。默认禁止未授权地址；Mock loopback 由测试显式放行。SSE 逐帧刷新、慢读有界背压、取消传到上游，响应提交后不改状态或伪造正常终止。
- [ ] 统一 `not_sent/sent/unknown` 证据及下游提交点（映射到 `upstream_not_sent` 等稳定原因码）。收到响应、部分写入、取消等不算已证实未发送。定义建连、首有效内容、流空闲、整请求各自超时，心跳不算有效内容；未提交时超时 `504`，提交后按协议终止。区分请求体大小和 `maxReplayBufferBytes`；M1 只发起一次尝试，重选/租约由 D-03 实现，超限单次流转发由 P-03 验收。

**验收**：`go test -race ./internal/dataplane/...`；覆盖无效 Key 零调用、模型限制空集、非法候选、故障分类、发包目标验证、上游取消、首帧早于结束及已提交后不重写。

### P-01 · Go 插件宿主和最小内置链

**依赖**：K-01。**主改**：`internal/plugins/registry/`、`internal/plugins/runtime/`、现有 `internal/plugins/builtin/` 实现及注册文件。

- [ ] 以具名工厂 + 版本注册/验证类别、声明阶段、配置 Schema 与兼容状态格式；按挂载预热、失败回滚、旧版本引用保持和关闭。只允许授权阶段读取投影；按挂载设置独立并发、队列、deadline、熔断及半开探测。必需阶段异常拒绝，可选阶段仅按发布时声明的后备策略降级；Go 回调超时不可强杀，丢弃迟到结果并限制未结束调用。保留 `logobs` 作为观察者，用有界异步队列对接。
- [ ] 把 `api-key`、`openai-chat`、`weighted`、`healthy` 和单端点执行接进可注入宿主的接口，不让 `httpexec` 自行拨号或整流缓冲。支持有界 Chat JSON/SSE 同协议信息、模型别名和真实上游 Token 用量：累计与增量区分，零/部分/缺失/不适用单独编码。`passthrough` 保留现有注册，完整挂载验收在 P-03。

**验收**：`go test ./internal/plugins/... ./tests/contracts/...`；断言插件配置无效无法预热、旧版本在活动引用存在时不能被关闭、权重 0 不进常规选路、观察者拥塞不改变结果、模拟 Token 不被当成生产数据来源。

### I-01 · 合并模式装配和纵向 E2E

**依赖**：E-01、C-01、C-02、C-03、D-01、D-02、P-01。**主改**：`internal/app/`、`cmd/inferbraid/`、`tests/e2e/configured_gateway_test.go`、`examples/standalone/`。

- [ ] 在 `serve` 中接真实 Admin、SQLite、发布协调器、进程内受信同步、DP 计划与入流、Go 插件宿主。默认正式推理路径按计划服务；`--upstream` 仍为隔离的本地演示，不能替代无计划拒绝逻辑。日志/诊断区分 `live/ready/committed/applied/admitted`。
- [ ] E2E 通过 Admin 写草稿、预览、发布两版并发真实 HTTP 请求。首尾分别断言 Mock ID 和计数；两个池测试权重切换，另有不可选端点计数为零。第一版的 SSE 在收到首帧后保持打开，发布新版后新请求去第二池，旧流完成且没有重放。另测错误 Key、失败候选、取消、用量和重启后按持久计划重新入流。
- [ ] 给 `examples/standalone/` 提供最小可运行配置与复现顺序，使用临时目录、随机监听和假密钥；输出版本、发布进度、上游实例 ID。

**验收**：`make build build-mock test-e2e`，通过 S1、S2、S3、S5 的 M1 项以及 S4 的 Chat 用量向量，不依赖 demo 参数。S3 的重放策略、S4 的多协议/准入/观察者验证由后续工单完成。通过上述真实链路后才把 README 的单机能力从演示标为「可配置」。

## 5. M2：分离部署、同步与生产请求生命周期

### C-04 · 动态发现绑定和观测轮次

**依赖**：K-01、C-01、C-02。**主改**：`internal/control/discovery/`；Admin 路由和驱动迁移通过其所有者合入。

- [ ] 以 `(Pool UID, bindingID)` 保存不可变发现定义的分区，Admin 按绑定 ID 操作，不经草稿名称反查；当前清单不进配置历史。当前受信写者按 CAS 换代；原子验证写者/清单版本，完整空集合立刻摘除。新旧绑定并行，预热、在服计划和在途尝试按引用保留；失联不等于已释放。退役后拒绝旧写者、旧 UID 和迟到更新，回滚不会恢复已退役清单。
- [ ] 管理刷新登记、领取时冻结观测范围、回执版本/摘要校验。领取后新刷新进入下一轮；普通推送可更新视图但不续期。权威读取后才应答，接管若失去刷新关联就让 DP 重发，禁止借用旧回执。限制并发、队列和单次批量。

**验收**：`go test -race ./internal/control/discovery/...`；虚拟时钟与真实 Store 测新旧绑定、清空、退役、接管、领取前后登记、重复领取及迟到旧回执。至少使用一个非 Operator 的假发现客户端完成接口契约。

### C-05 · 共享 Store、迁移与接管

**依赖**：C-03、C-04；C-02 提供发布事务接口后可先写共享驱动。**主改**：`internal/control/store/{postgres,mysql}/`、`tests/store/`。

- [ ] PostgreSQL 为首个共享部署基线，MySQL 使用同一 Store 一致性套件独立验证；SQLite 仍为单机，不当共享 HA。事务与锁覆盖发布、成员、撤销与相关代际；变更通知只唤醒，丢失时一致读和周期对账恢复。
- [ ] SQL migrations 独立版本、互斥、可恢复，先扩展/迁移后收缩。经过独立连接、并发事务与崩溃重启验证；CP 接管从持久候选与原期限恢复，不重复提交或重编译。

**验收**：`make test-store`，使用真实 SQLite/PostgreSQL/MySQL；隔离不可用时仅认定跑过的驱动。注入提交前后断开、基线并发、丢通知和 DB 迁移中断。

### D-03 · 本地端点/撤销视图、准入、租约和回退

**依赖**：D-01、D-02；C-03、C-04 的接口通过后可用夹具开发，真实故障场景在 I-02 验收。**主改**：`internal/dataplane/{discovery,revocations}/`；延伸 D-02 的 `attempt/`，不得与 D-02 同时改同一文件。

- [ ] 分离配置、端点、撤销三类游标；重点测试全量与增量之间不漏变更，断档仅重订相应分区，清空不等于未知。DP 从本地单调 `t0` 锚定期限，仅当前会话的匹配回执、应用同版本和摘要后可延到 `t0+上限`。只为预热、生效和未排空仍依赖的分区续期，刷新抖动、批量与失败重试有界。普通推送即时应用已知清空和撤销，但不延期。发现到期停止新尝试，不强制断既有流；显式沿用最后清单的池仍检查本地健康且不宣称有界摘流。硬撤销截止取消关联流。
- [ ] 支持有界请求级排队、池级并发租约、端点预留及独立幂等键。明确限制作用域，本地与共享硬配额不混用；支持 `429`/`Retry-After` 与依赖 `503` 的差异。请求准入只执行一次，同池重选保留有效池租约，跨池先释放旧尝试与池租约。记录句柄后才能执行；正常、超时和取消按逆序释放，续期/释放/`OnFinish` 由原插件版本处理，失联由 TTL 收敛，硬租约到期取消关联流。已发送或未知默认不重放；仅在目标和协议提供可验证幂等且显式启用时可放行，仍受重放字节、剩余预算、下游提交和强制拒绝约束。

**验收**：`go test -race ./internal/dataplane/...`；测试迟到摘要、本地未安装视图、掉线到期、轮换代际和无合规目标；反例断言无新拨号、无重复租约、无回退绕过授权。

### I-02 · 分离部署、mTLS、状态和诊断

**依赖**：I-01、C-03、C-04、C-05、D-03。**主改**：`internal/app/`、`cmd/inferbraid/`、`deploy/core/`、`tests/integration/`（执行器子目录归 P-06）。完整 Explain 在 I-03 验收。

- [ ] 交付 CP-only、DP-only 与合并模式。启动时绑定服务身份、发布组与证书信任，ControlSync 支持连接代际、重订、全量分片验摘要和分区队列；大快照不能饿死撤销、摘流和续期。CredentialDelivery 单独授权。分离 Admin HTTPS/gRPC 走相同权限/DTO；DP 运行不初始化 SQL 或 K8s 依赖。证书与信任变更纳入混部与重连验证。
- [ ] Admin 展示候选、已提交、各 DP Applied、端点与观测水位、摘流进度；诊断仅授权、脱敏、受限且不发送推理、不申请租约。连接重放、错组身份、分区过期均不得扩大权限。
- [ ] 使用两 CP、两同组 DP、一个跨组 DP、真实共享 Store、可控发现和 Mock。换 CP 或丢通知后恢复已持久候选，分别验证「已提交但未收敛」「两 DP 均已应用」、凭证拒绝、失联不能自动退出门禁。跨集群同步器仅用 Admin 管理发现和发布，模拟从普通 L7 入口按 `Entry` 灰度转入；不要求私有平台接口。

**验收**：`make test-integration`；S6–S7 通过，网络身份验证用实际 mTLS，Store 使用独立进程/连接。模拟进程内 RPC 的测试只算契约证据。

### Q-01 · 质量门禁、制品和可复现校验

**依赖**：K-01 的生成配置；可与 Core/Operator 并行补目标，所有权仅工程文件。**主改**：`Makefile`、`.golangci.yml`、`.github/workflows/`、`scripts/`、`CONTRIBUTING.md`。

- [ ] 固定 CI 与本地 Go/golangci-lint/Buf 兼容版本；让 `make ci` 检查格式、依赖、vet/lint/测试且不静默改源码，Core 与 Operator 分离。生成物可复现、合并前校验 Schema 和兼容版本；使用 Buf/生成插件的实际退出码，工具不在时不能记为通过。
- [ ] 按第 8 节登记 Store、跨进程、Operator、K8s、升级、兼容、性能入口。CI 将轻量测试与依赖测试分开，显式记录触发条件。可重复构建 Core 和 Operator 镜像/清单，生成含摘要和版本的制品；不提交密钥和真实环境。

**验收**：在本地干净环境运行 Core/Operator 各自门禁，检查生成前后无非预期差异；对 CI 留下可查的执行证据。只有有运行结果的 workflow 才记录远端已验证。

## 6. M3：完整插件、接入组件与生态

### P-02 · 外置 gRPC/UDS、WASM、CEL 载体

**依赖**：K-01、P-01。**主改**：`internal/plugins/runtime/{grpc,wasm,cel}/`、`tests/compat/plugins/`、`examples/plugins/`。

- [ ] gRPC 分服务覆盖 Auth、L1、L2、Transform、MetricsCollector、Observer；TCP mTLS、UDS 对端身份，限制数据投影、消息大小、deadline、并发与错误语义。有副作用的租约和幂等符合 SDK；不同版本固定服务寻址，不让新版冒充旧版收尾。
- [ ] WASM 用纯 Go wazero，检查制品来源/摘要和声明的签名策略，版本化 `describe/init/invoke` 单 `i32` 返回、Protobuf 编码、缓冲所有权与 `free` 协议。维护每挂载点实例池和资源上限，发生 trap 的实例移出；不给未授权的网络/文件权限。CEL 固定声明环境、函数集和预算，CP 检类型，DP 预热，缺失/错误不同于 `false`。矩阵遵循[插件开发手册](../../inferbraid-plugin-development.md)，不强制所有类别乘所有载体。
- [ ] 通过同一组阶段向量比较各载体适用组合；Shadow/Explain 外置试算只获隔离的只读权限。压力/取消后丢迟到结果，非法输出不放行硬约束。交付不改 Core 源码即可运行的第三方 L1 准入和 L2 批量打分示例，供 I-03 做真实换版验证。

**验收**：`make test-compat`；覆盖旧 SDK/新宿主、不可兼容能力拒预热、新旧版本并存、异常缓冲/超时和带租约服务重启，不以能序列化替代语义兼容。

### P-03 · 推理协议适配与状态归属

**依赖**：I-02；K-01、D-02、P-01 的协议与传输夹具齐备即可实施，跨 DP 状态场景要用真实链路验收。**主改**：`internal/plugins/builtin/protocol/`、`tests/contracts/testdata/protocol/`（公共向量格式由 K-01 维护）。运行时路由入口改动由 D-02 所有者接入。

- [ ] 补全 `openai-chat` 工具流、`openai-responses`、`openai-embeddings`、`anthropic-messages`、`rerank`、`json-passthrough`、`passthrough`，逐操作声明角色、路径、能力、响应和用量字段；实现授予模型可见性的 `/v1/models`，不请求上游模型列表。
- [ ] 使用独立操作族与方向语义校验组合。Chat 与 Messages 工具流保留调用 ID、参数增量、索引、结束及错误；无法转换的必需特性发包前拒绝。Embeddings 保留向量顺序、rerank 保留原文档索引；不为非 Token 操作捏造用量。
- [ ] Responses 在调度前校验输入状态引用；输出在首次下发前完成归属登记，跨 DP/升级可验证。不透明引用或兼容解析服务需校验授权范围、状态域、所有者/代际和有效期；登记失败不下发，解析不可用、无主、过期或错代际均不能靠粘性猜测。不为大正文绕开强制检查；仅适配器、改写、准入及必要检查均支持流式时才能单次转发。

**验收**：`go test ./internal/plugins/builtin/protocol/... ./tests/contracts/...` 及 `make test-integration` 中的跨副本状态用例。工具流、`/v1/models` 未授权过滤、用量字段、状态校验失败零调用均有黄金向量。

### P-04 · Auth、L1、L2 与 Transform 策略

**依赖**：D-03、P-02、P-05；K-01、P-01 就绪可先用调度信号夹具开发。**主改**：`internal/plugins/builtin/{auth,l1,l2,transform}/`。

- [ ] 完成 `api-key`、`jwt`、`forward-auth`：主身份唯一，后续 Verify/Enrich 只补获准字段或缩小授权；校验 JWT 签名/签发方/受众/有效期。空模型列表、身份冲突、属性冲突均按契约拒绝；外部 Auth 做显式可信映射。
- [ ] L1 补 `header-match`、`weighted`、`failover`、`cel`；在满足硬约束的候选上按灰度、粘性、权重择优，可信属性与普通 Header 不混用。L2 补 `healthy`、`least-request`、`least-latency`、`prefix-cache`、`gpu-usage`、`session-sticky`。有界候选集按 ID 校验 `[0,1]` 分数，缺评分与零分不同；每挂载点只一个最终选择器。默认用 Top-K 加权随机或 Power-of-Two Choices 叠加本地在途惩罚，显式模式用确定性最高分并稳定消歧。`weight: 0` 只按显式故障回退/能力兜底规则。
- [ ] `header-inject`/`body-patch` 只改允许字段；影响有效特征的路由前改写须重新提取和授权，选池后改写须复核原准入预算和能力，禁止篡改主体、路由键或状态归属。流式响应只允许有界窗口；响应已提交时的拦截按协议终止，改写不污染真实 `Usage`。用可替换的配额示例验证共享租约接口，不引入计费。

**验收**：`go test ./internal/plugins/builtin/auth/... ./internal/plugins/builtin/l1/... ./internal/plugins/builtin/l2/... ./internal/plugins/builtin/transform/...`；测试重复选择、越界分数、过期样本、未授权改写、回退不重扣请求级配额、能力降级不放宽硬约束。

### P-05 · 信号生产、可观测与诊断投影

**依赖**：P-01、C-04、D-03；可先用阶段投影、假发现和假时钟开发。**主改**：`internal/plugins/builtin/{metrics,observer}/`、`internal/dataplane/signals/`。

- [ ] 交付 `vllm`、`sglang`、`generic-prom`，归一端点 ID/代际、来源、采样时间、语义版本和有效期。适配模型就绪、静态端点主动探活以及外部池被动熔断的健康输入，和发现/负载信号区分。近似前缀不是 KV 命中；真实 KV 事件使用独立版本，按模型版本、实例代际和缓存域隔离。
- [ ] 交付 `prometheus`、`otel-trace`、`access-log`、`http-batch-sink`。限批量/队列与脱敏，用量事件按尝试记录稳定事件/请求/尝试 ID、作用域、对外和上游模型、结果、用量及完整性；失败尝试不混入客户端用量。积压计数、丢弃不阻塞请求。不写账单或结算队列；指标和日志可供状态诊断，无密钥和高基数私有正文。

**验收**：`go test ./internal/plugins/builtin/metrics/... ./internal/plugins/builtin/observer/... ./internal/dataplane/signals/...`；本地指标/OTLP/HTTPS 接收夹具，注入慢或不可用 sink，确认调用计数、延迟边界及脱敏。监测迟到样本不被到达时间重新标为新鲜。

### P-06 · 执行计划扩展与 PD

**依赖**：D-02、D-03、P-03；K-01 所有者登记计划类型和能力。**主改**：`internal/plugins/builtin/upstream/`、`tests/integration/executor/`。

- [ ] 完成单端点 HTTP/SSE 契约；以引擎扩展交付一个可验证的 Prefill/Decode 执行器及版本化交接计划。所有角色来自同一授予的 Pool，内核验证版本、可达和凭证；未注册计划/执行器在编译或预热时拒绝。
- [ ] 整理多步骤发送证据、部分失败、取消和预留清理。只要任一步可能已发送，不报告整体 `not_sent`；无权威汇总的 Token 不跨角色相加。明确参考实现与实际支持引擎版本，不从 Mock 推断生产引擎兼容性。

**验收**：`go test ./internal/plugins/builtin/upstream/... ./tests/integration/executor/...`；双角色 Mock 检查交接顺序、角色/池范围、部分失败无重复执行及逆序释放。

### O-01 · 独立 Operator 模块、CRD、部署与 API 映射

**依赖**：K-01 的 Admin 契约；可在 Core 后续阶段用假 Admin 并行。**主改**：`operator/{go.mod,go.sum,api/,config/,cmd/,Makefile}`、`operator/internal/translate/`。

- [ ] 创建独立模块和镜像，生成 `inferbraid.com/v1alpha1` 五类 CRD Schema、RBAC、状态子资源和客户端；Kubernetes 依赖只在 Operator。映射至 Admin 逻辑 DTO，Secret 只按授权范围投影；不直连 Store、不 import Core `internal/`、不创建或删除模型 Deployment/Pod。
- [ ] 提供镜像/部署清单、版本标签、权限范围及对 CP 的身份配置。CLI 与其他调用方可复用同一公开 Admin 客户端，不依赖 Kubernetes 类型。

**验收**：`make test-operator`；`envtest` 验证结构化 Schema/defaulting/状态子资源，同义 CRD 和 Admin 样例落到相同逻辑声明；检查 Core 依赖树无 `client-go`。

### O-02 · Reconcile、发现与状态回写

**依赖**：O-01、I-02；I-02 未合入时可用 C-01、C-03、C-04 的 Admin 契约夹具。**主改**：`operator/internal/{controller,discovery,status}/`、`operator/tests/`。

- [ ] 按 namespace Watch 五类 CRD/Secret、Pod 标签（可分 PD 角色）或 Service/EndpointSlice；静态端点直接映射。按授权导入 Ready 端点的地址范围、身份与代际，区分逐副本寻址和聚合代理地址。幂等 Reconcile 与周期全量修复。以来源 UID/generation 标识每代，相关声明按显式批次齐备才请求发布；记录 `source`、显式基线和稳定发布 ID。重复提交或 API 响应丢失后查询原发布；旧 UID 不误删重建对象，删除 CP 镜像不删除 CRD。
- [ ] Secret 写入按来源 UID/版本/key 去重、不读取明文回显；按 `(Pool UID, bindingID)` 管理写者、Ready 清单、观测领取与回执。领取后再做权威观测或使用可证明覆盖的缓存进度，旧缓存/保活不延期。旧绑定仍有引用时不得按新选择器刷新。
- [ ] `.status.conditions` 比较目标 generation 和实际目标组应用状态：`Accepted` 是受理；`Programmed=True` 仅当目标组有获准接流量的成员且均应用该声明代际；部分应用、空组提交、旧代状态不能冒充已生效。超时/失败用 `Degraded` 和稳定原因码，按事实更新 `observedGeneration`。

**验收**：`make test-operator` 测状态机与重试；`make test-k8s-e2e` 用实际 apiserver、Operator、Core 与 Mock，覆盖 Secret 轮换、显式空端点、绑定交接、CRD 重建/删除、管理员删除镜像后恢复以及发布部分应用。

### O-03 · Gateway API 翻译与 EPP 委托

**依赖**：O-02、D-03；可分别用 CRD、Admin 和选点契约夹具开发。**主改**：`operator/internal/gatewayapi/`、`internal/dataplane/epp/`，允许拆成两个会话，集成接线由各模块所有者合入。

- [ ] 明确支持的 Gateway API/Inference Extension 版本和字段，映射到逻辑资源及相应状态，不默默吞掉必需字段。有且仅有已声明场景可标记 `Programmed`，不隐含承诺 EPP 支持。
- [ ] EPP 适配 `ext_proc`，将结果映射为当前池的 ID/代际，完成硬约束、执行计划与传输复核。不信任任意地址或旧代际，不隐式回退本地 L2；失败走已声明策略。

**验收**：`make test-k8s-e2e` 中分别验收资源翻译和 EPP；EPP 返回已摘除端点或超时，断言不误拨号、不跑第二套 L2。

### U-01 · CLI 与可运行示例

**依赖**：I-01；可先对 K-01 的 Admin 夹具开发。**主改**：`internal/cli/`、`tests/cli/`；`cmd/inferbraid/` 注册由集成所有者负责。

- [ ] 以同源 Admin 客户端实现声明写入、`apply/preview/publish/status` 和 Explain；显式 namespace、releaseGroup、baseRevision 和发布 ID。查询失败、已提交和未收敛分别返回机器可读结果，发布超时用原 ID 续查。

**验收**：`go test ./internal/cli/... ./tests/cli/...`；对模拟和真实 Admin 断言版本冲突不覆盖、预览无副作用、部分应用不报告完成、敏感值不回显。

### U-02 · Dashboard

**依赖**：I-02；可先对 K-01 的 Admin 夹具开发，完整 Explain 在 I-03 联调。**主改**：`dashboard/`。

- [ ] 独立 Web 部署，采用同源 OpenAPI 客户端。资源视图、差异、发布、成员应用、来源、可读失败原因和 Explain；表单冲突保留输入、不自动覆盖。密钥写入不留浏览器持久存储、不回显；后端 Admin 复核身份与授权。删除 CRD 来源镜像明确会被重新协调。

**验收**：`make test-dashboard`；表单校验、无权限拒绝、发布未收敛、密钥脱敏、来源和删除须通过同一 Admin 契约夹具及浏览器交互测试。

### I-03 · 全插件链、无副作用诊断和端到端验收

**依赖**：I-02、Q-01、P-02～P-06、O-03、U-01、U-02。**主改**：`tests/e2e/full/`、`examples/{plugins,split,kubernetes}/` 的集成示例；装配变更交相应所有者，`examples/plugins/` 的独立插件源码仍由 P-02 维护。

- [ ] 接入四种载体与九类阶段；对同一 `active`/`shadow` 配置发布、升级、回滚，观察差异、延迟和独立预算。证明 Shadow 不拨号、不扣额度、不占租约、不写业务状态，过载可跳过。Admin Explain 使用目标组已生效计划，受独立诊断权限、审计和限流保护；只输出脱敏的候选淘汰、评分和模拟结果，真实 L1/L2/尝试轨迹经授权的请求追踪查询。
- [ ] 非单机能力走真实入口：Chat → Messages 跨协议工具流、`by_path` JSON/原样透传、external 池跳 L2、同池重选和跨池回退、跨 DP 响应状态、断线续期、接收方不可用等。每种插件至少有自身契约测试，支持组合有纵向 E2E；不要求九类插件与四类载体做无意义的笛卡尔积。
- [ ] 运行独立 Operator 与实际 CRD，将 `Programmed` 与 Admin/CLI/Dashboard 以及真实 Mock 调用对照；验证同组部分应用与不同组分别发布。提供通用外部 Admin 同步器样例或测试，不依赖平台私有适配。

**验收**：`make test-e2e test-integration test-compat test-k8s-e2e test-dashboard`，用例 S1–S9 对应工单均有证据。通过注册 → 预热 → Shadow → 新版 active → 排空 → 回滚的完整链路；不能以各包各自通过代替集成。

## 7. M4：滚动升级、性能及交付

### R-01 · 摘流、替换、故障恢复和状态演进

**依赖**：I-03；提前验证核心摘流时只需 I-02、D-03、P-02、C-05。**主改**：`internal/control/withdrawal/`、`internal/dataplane/drain/`、`deploy/upgrade/`、`tests/upgrade/`；Admin、同步和部署入口由对应所有者接入。

- [ ] 先让有容量、兼容现网计划的替代 DP 实际接新流量；持久化摘流操作 ID、目标实例与入流/会话代际、入口覆盖范围及版本。真实 L7 屏障须涵盖直连和既有 HTTP/2/keep-alive 的新请求；新入口先继承屏障，已发送请求等接纳或结束，状态不明不重放。`handoff` 后 DP 停收并报告 `Draining` 才退出门禁，在途/排队/响应未写完/必要收尾归零后报告 `InstanceDrained`。只有 `isolated` 或可信终止证明时仅解除失联阻塞，不计为无损。
- [ ] 分别滚动 CP、DP、Operator、插件服务和 Store：保留旧请求、旧租约及旧版本，宿主先行再启能力；回滚先收敛到兼容新 revision，禁止撤销/代际倒退。旧插件实例要接续同版本租约，否则保留到用完；CRD 版本转换与回写、Store/插件 Schema 扩展迁移收缩均保留回滚窗口。入口确认缺失暂停替换，CP 接管和过期保护保留可审计状态；`SIGTERM` 兜底有界，强制取消计数。

**验收**：`make test-upgrade`；真实 L7 并发长短流、双 DP 与共享 Store；有屏障时没有新增失败、截流、重放，超预算强制取消单独计数，不把断开控制流或 `SIGTERM` 正常退出当作无损。

### R-02 · 性能基线、支持矩阵和发布资料

**依赖**：R-01。**主改**：`tests/perf/`、`docs/` 中当前能力清单和运维说明、发布制品说明。

- [ ] 比较 Mock 直连、纯代理、默认 L1/L2、WASM、外置 RPC。同硬件、负载、并发、TLS 和连接复用，报告各段首有效内容/TTFT、P50/P95/P99、吞吐、CPU/RSS、连接与队列水位。混压动态端点、慢客户端、故障切换、长流与热切换，测高峰资源和可恢复性。验证刷新提前量覆盖续期尾延迟、切换重试和余量，再声明 SLO。
- [ ] 建版本兼容/支持清单，分别列 Go 工具链、Admin、Sync/Plan、插件载体、协议方向、引擎、Store、K8s、Gateway API/EPP、可用摘流方式；明确 Mock、真实依赖和真实模型证据的区别。按实际结果更新可运行示例及 README，不把设计当支持承诺。
- [ ] 面向开源发布检查文档与样例：使用通用外部平台名、`example.com` 地址、假密钥和 Mock，不带内部服务、真实环境或业务载荷；将设计参考与实际支持分开，保留公开依赖和参考链接。示例用独立环境从零安装、运行和清理。

**验收**：`make test-perf` 产出可复跑报告；每项支持声明关联测试、环境和版本。没有实测结果的性能数字和生产兼容组合不标为支持。

## 8. 验证入口与场景

现有可运行：`make build`、`make test-e2e`、`make check`、`make race`、`make lint`。其中现有 E2E 只是演示反代。新增任务中的包路径、测试文件和 Make 目标是交付产物，未创建前不能声称已运行。

| 入口 | 由谁落地或维护 | 必须使用的环境与断言 |
| --- | --- | --- |
| `make check` / `make race` / `make ci` / `make test-e2e` | Q-01、I-01 | Go 基线、临时 SQLite、本地 Mock；代码生成与运行输出分别验证 |
| `make test-contract` / `make check-api` | K-01 与 Q-01 | 黄金向量；OpenAPI 校验、`buf lint`、对共同基线的 `buf breaking`、生成后 git diff 校验 |
| `make test-store` / `make test-integration` | C-05、I-02、Q-01 | 真实 SQLite、PG、MySQL；CP/DP 真实进程与 mTLS，假发现/假证书 CA/Mock 模型 |
| `make test-compat` | P-02、Q-01 | 旧/新 SDK、制品、宿主与计划混用；版本不兼容具备明确拒绝信号 |
| `make test-operator` / `make test-k8s-e2e` | O-01～O-03、Q-01 | 先 envtest，再 kind 或等价隔离集群；真实 CRD/RBAC/Watch、Mock 推理实例 |
| `make test-dashboard` / `make test-upgrade` / `make test-perf` | U-02、R-01、R-02、Q-01 | Admin 契约夹具；真实 L7/HTTP/2/共享 Store；可控负载与可复跑报告 |

按以下场景交付独立报告；不以行覆盖率代替行为证据。

| 用例 | 验证步骤和失败判定 | 对应任务 |
| --- | --- | --- |
| **S1** 无计划/发布 | 新 DP 请求不进入上游；建声明、预览和发布，确认 `Applied` 与入流后才接请求。预览和失败候选不改变当前 Plan | C-01、C-02、D-01、I-01 |
| **S2** Auth/L1/L2 | 错 Key、模型拒绝时两个池都零请求；合法请求只命中选定池的健康端点。失败/超时的插件不扩权 | D-02、P-01、P-04、I-01 |
| **S3** SSE/切流/取消 | M1：Mock 发首帧后等待屏障，客户端收到首帧才解除；切版后新请求去新池，旧流完成，断连传播取消。M2/M3：启用回退仍不得重放状态不明或已提交的响应；四段超时分别留证 | D-01～D-03、I-01、I-03 |
| **S4** 用量/策略 | M1：Chat 的零、部分、缺失及按协议聚合；M2/M3：非 Token、累计/增量、按尝试区分；准入失败或异步 sink 积压不重复占用额度、不阻塞流 | P-01、P-03、P-05、D-03、I-03 |
| **S5** 单机持久化 | 并发基线冲突、首次空组提交、入流重试、旧 ACK 拒绝、重开 SQLite 后恢复已提交计划；之前未获准的实例仍不得接请求 | C-02、D-01、I-01 |
| **S6** 多 CP/DP/发现 | 接管不重编译、不降游标；两份绑定并存；旧观测不得续期，失联成员不能被误删，部分应用日志不写成全组收敛 | C-04、C-05、I-02、D-03 |
| **S7** 凭证与租约 | 错组、撤销后、未获配版本的领取被拒；热轮换的在途请求固定版本；复核后才发送，TTL 与收尾按作用域触发 | C-03、D-03、I-02 |
| **S8** 插件和协议 | 旧/新制品兼容、Shadow/Explain 零副作用、非法结果、工具流/状态归属、未知能力零发送、PD 部分失败不重放 | P-02～P-06、I-03 |
| **S9** Operator/客户端 | K8s 端点与 Secret 收敛、Ready 清单变更、CRD UID 与代际映射；`Programmed` 不提前；EPP 不重复选点，CLI/Dashboard 状态一致 | O-01～O-03、U-01、U-02、I-03 |
| **S10** 维护与性能 | 双副本长短流、L7 确认丢失、DB/插件升级迁移、发现刷新压测与回归。区分无损、强制取消与失联隔离，报告实测预算 | R-01、R-02 |

**报告最小字段**：基线与配置 revision、对应任务/用例、工具和依赖版本、实际运行命令、结果及跳过理由。失败时附发布/入流/会话代际、调用计数和脱敏日志。单测、契约、真实链路、真实模型兼容与性能结果分别登记。

**架构核对索引**：

- 总纲和开发指南：K-01、M1～M4；组件交接：C-01～C-05、I-01～I-03、O-01～O-03、U-01/U-02。
- 插件开发和插件契约：K-01、P-01～P-06、C-02/C-05（Store）、I-03（整链发布和诊断）。
- 推理协议：D-02/D-03、P-01、P-03、P-06、I-03；同步契约：C-02～C-05、D-01/D-03、I-02、R-01。
- 升级契约：R-01/R-02，含真实 L7 证明、外置服务状态接续及回退演练。

## 9. 跨模型交接和合并

1. **共同基线**：协调者确认基线 SHA、本文版本、K-01 Schema/fixture 版本。各模型/会话按任务 ID 从同一可获取的提交创建独立分支或 worktree；未提交文件不会随 worktree 复制。无需读旧聊天，只需本文件、`AGENTS.md` 和任务列出的参考契约。
2. **路径所有权**：契约协调者合并 `api/`、`sdk/` 和共享向量改动；`C-01` 持有 Admin 路由；`C-02` 持有发布/SQLite 入口；`P-01` 持有总注册文件和内置公共装配；`I-01/I-02` 依次持有 Core 装配；`O-01/O-02` 依次持有 Operator 装配；`Q-01` 持有根 Make/CI。首个任务合入后，同路径后续任务从更新后的集成基线接手；在旧基线上开始的会话合并前同步并复验。本工单的 `go.mod` 依赖提案交所在模块负责人收口。其他工单实现独立包和测试并提交接线差异。
3. **开发和审查**：每项先添加能失败的行为测试，再实现到指定验证入口；状态迁移先合语义、再接线。遇到公共接口变更，写明原行为、兼容性影响、样例差异和受影响任务，由契约协调者合并；消费者不各自加一套替代 DTO。每项可交付独立差异；合并按依赖，不按完成先后。
4. **交接记录**：交付任务 ID、基线 SHA、分支/变更、已验接口版本、运行命令和结果、未验证项、回滚或迁移注意点、需要哪个所有者接线。已实现、已接线、已验收分开报告。

可直接复制给另一模型：

```text
实现《InferBraid 全架构开发与验收计划》的任务 <ID>。
基线：<SHA>；独立工作区：<worktree>。先读 AGENTS.md、该任务和它引用的规范。
只改任务拥有的路径；公共契约以 K-01 Schema 和 tests/contracts/testdata 为准。
先补该任务的失败与成功行为用例，再实现。模型后端使用本地 Mock。
交付：变更与测试入口、实际通过/跳过结果、兼容性注意点、需要其他任务合入的接线。
若共享接口有缺口，提交最小契约差异和测试向量；不在当前工单内另建平行协议。
```

首轮建议：**K-01 与 E-01 同时开始。** 公共向量可用后，按 `C-01/C-02`、`D-01/D-02`、`P-01` 分派给独立会话；I-01 在真实的「Admin → 发布 → 入流 → Mock」E2E 通过后收口。Operator 可以在 Admin 契约稳定后沿 O-01 用夹具开始，真实收敛由 O-02/O-03 随 M2/M3 验收。
