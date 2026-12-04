# InferBraid：微内核全插件化双层云原生 AI 推理网关架构设计

> **版本**：Final Architecture Spec v1.0\
> **定位**：基于 Go 实现的**微内核、全插件化、双层（L1/L2）云原生 AI 推理网关**。\
> **设计目标**：一套架构同时满足「多模型中转与业务准入（L1）」「单模型多副本引擎感知调度（L2）」「全链路业务热扩展」与「云原生解耦交付（Core + 独立 Operator + 独立 Dashboard）」。

---

## 1. 背景与总体定位

### 1.1 问题背景：AI 网关的两层割裂

生产级 AI 推理流量有两个决策范围。开源项目已有重叠能力；InferBraid 的定位是让两层策略分别配置、热更新，并在同一个请求追踪中解释两次决策：

| 层次 | 核心诉求 | 开源实践 |
| --- | --- | --- |
| **L1 · 服务间路由与准入** | 单入口对外提供多个逻辑模型；同名模型映射到多个上游版本或供应商；支持分流、回退与业务准入 | LiteLLM model group、Kthena ModelRoute、SMG 多模型和本地/外部 worker |
| **L2 · 池内副本调度** | 在池内按请求负载、队列、延迟、前缀/KV 缓存和资源使用率选副本或实例组合 | Kthena 调度插件、SMG 缓存感知与 PD、llm-d 调度 Profile |

### 1.2 核心架构原则

1. **微内核 + 全插件化**：协议解析、鉴权策略、L1/L2 路由调度、请求改写、引擎指标采集、观测与存储适配均通过各自类型的插件接口实现。内置与外部插件遵循相同的阶段契约，但不共享相同权限；候选范围校验、密钥交付、响应提交、取消传播及快照激活由内核负责。
2. **双层正交分层**：L1 解决「逻辑模型 → 候选服务池」，L2 解决「单一服务池 → 副本实例」，作用域与扩展点严格分离。
3. **控制面/数据面、K8s 与核心解耦**：网关核心零 K8s 依赖，不提供本地文件热重载，统一通过 **Admin API** 管理配置；K8s CRD 能力通过独立进程 **`inferbraid-operator`** 交付，Web 管理通过独立 **`InferBraid Dashboard`** 交付。
4. **不可变版本与安全隔离**：插件采用不可变 `name@version` 模型支持 `active` 与 `shadow` 并存；密钥独立存为 `Credential` 并信封加密。资源用 `source` 标明声明来源，用 `revision` 做并发控制，写权限由 Admin API 的 RBAC 决定。
5. **明确非目标（Non-Goals）**：不做模型工作负载编排（不管理 Deployment/Pod 生命周期）；不在核心引入 `client-go` 或耦合特定平台的私有系统。核心记录推理 Token 用量，不负责计价、扣费、账单、对账或计费用量的持久化交付；有此需求的用户通过 `Observer` 插件和下游系统扩展。Token 配额属于准入策略，与计费无关。

---

## 2. 总体系统架构

核心网关由 **Control Plane + Data Plane** 组成，可合并运行或分别部署。**Operator、Dashboard 和 CLI** 是独立可选的接入组件：

```mermaid
flowchart TB
  subgraph Clients["上层控制入口（独立部署，统一调用 Admin API）"]
    Op["inferbraid-operator（独立 K8s Operator，可选）<br/>Watch CRD / Secret / Pod / EndpointSlice<br/>翻译并 Reconcile → 回写 CRD Status"]
    Dash["InferBraid Dashboard（独立 Web UI，可选）<br/>API 资源管理 · 来源标识 · Explain 调试"]
    Plat["外部平台 / CLI<br/>企业平台同步器 · inferbraid apply"]
  end

  subgraph Core["InferBraid Core（纯 Go，零 K8s 依赖；支持单进程合并或分离部署）"]
    CP["Control Plane（Admin API :9090）<br/>认证/RBAC · Schema 校验 · source 标识 · revision 乐观锁<br/>Status 聚合 · 自有 gRPC 增量快照与端点广播协议"]
    Store["Store 插件（唯一事实源，推荐关系型 DB）<br/>单机：SQLite · 多副本生产默认：PostgreSQL / MySQL"]
    DP1["Data Plane #1（:8080）<br/>零 DB 凭证 · RCU 内存快照 · 微内核管道 · 插件运行时"]
    DP2["Data Plane #2（:8080）<br/>零 DB 凭证 · RCU 内存快照 · 微内核管道 · 插件运行时"]
  end

  Op <-->|Admin API + Status Watch| CP
  Dash <-->|Admin API| CP
  Plat -->|Admin API| CP
  CP <--> Store
  CP -->|gRPC Stream 增量快照下发| DP1
  CP -->|gRPC Stream 增量快照下发| DP2
```

### 2.1 组件边界与部署弹性

| 组件 | 定位 | 关键设计 |
| --- | --- | --- |
| **`InferBraid Control Plane`** | 唯一配置写入口与快照分发中心 | 提供带认证（Bearer / mTLS）的 REST/gRPC Admin API，负责校验、信封加密、持久化到 `Store` 插件，并经增量流向数据面下发不可变快照；聚合各数据面副本状态供查询与 Operator 回写 |
| **`InferBraid Data Plane`** | 请求代理、双层调度与插件运行时 | **零 K8s 依赖、零配置库直连凭证**；从控制面加载快照，在本地处理请求，独立扩容 |
| **单二进制合并模式** | 开发、测试与中小规模部署 | `Control Plane + Data Plane + SQLite` 可在单个进程内一键启动，零外部依赖，代码内部保持严格的模块接口边界 |
| **`inferbraid-operator`** | 独立 K8s 控制面适配器（可选） | Watch `Entry`/`ModelRoute`/`BackendPool`/`PluginVersion`/`Credential` CRD、同集群 `Pod`（Label）与 `EndpointSlice`（Service），幂等调 Admin API 并支持周期 Full Resync；将网关真实运行态回写至 CRD `.status.conditions`。Gateway API 资源翻译在 Operator，新增协议或调度语义仍需对应的数据面插件 |
| **`InferBraid Dashboard`** | 独立可视化控制台（可选） | 仅对接 Admin API，不编辑 Kubernetes CRD；显示资源来源，提供发布差异、生效状态和 `Explain` |

### 2.2 资源来源与协调

1. **资源来源（`source: api | crd`）**：Admin API 根据认证调用者和同步上下文记录来源；CRD 来源附带集群、命名空间、名称及 UID，普通客户端不能改写来源元数据。`source` 用于展示和追踪，不是写入授权。CRD 仍是 Kubernetes 侧声明，Store 持有网关收到的配置记录。
2. **Operator 边界隔离**：按授权作用域与 CRD UID 进行幂等同步、重试和删除，防止同名资源重建后被旧事件覆盖。Admin 状态关联来源 UID/generation、声明 revision、目标组及实际应用计划；Operator 据此回写该代的 `Accepted`、`Programmed`、`Degraded` 和 `observedGeneration`，不把 API 写入、空组提交或上一代已经收敛视为本代已应用。
3. **允许删除网关侧同步记录**：有 RBAC 权限的用户可通过 Admin API 删除 CRD 来源记录，不按 `source` 特判拦截；仍遵循通用引用校验与发布流程。删除不会写回 Kubernetes；只要原 CRD 仍存在，Operator 在下次协调或全量同步时可重建记录。Dashboard 删除确认提示这一点。长期变更或永久删除应修改 CRD 声明；通过 API 修改网关侧记录也不会回写 CRD，并可能被协调覆盖。
4. **乐观锁并发控制**：已有对象的更新和删除校验 `revision`（或 `If-Match`），防止并发覆盖；Operator 重试时重新读取当前版本，按 CRD 声明收敛。旧 UID 的删除事件不得删除重建后的资源。
5. **授权作用域**：资源身份包含命名空间（`namespace`，默认 `default`）；引用默认不得跨命名空间，跨命名空间共享须显式授权并由服务端校验。网关核心不内置独立 `Tenant` 模型；编辑、插件注册、插件激活、凭证管理、诊断权限分别授予。

### 2.3 多资源发布与紧急撤销

- **声明与生效分离**：API/Operator 可以先保存尚未闭合的声明并报告依赖待就绪；发布时针对指定的目标发布组（`releaseGroup`，默认 `default`）验证整个依赖闭包（引用、权限、插件兼容性及能力），基于 `baseRevision` 将一批变更编译为不可变候选快照。CRD 非事务写入时，Operator 将相关声明归入显式变更批次，待目标代际齐备后提交；不以事件到达顺序推断批次。草稿和候选快照都不改变请求行为。
- **发布状态机**：`Accepted → Validated → Warming → Committed → Converged`。每个发布组同一时间只有一个 `Warming` 候选；并发提交返回冲突，过期 `baseRevision` 不自动重放。成员记录、入流代际和摘流状态与发布操作串行化。候选须获得当时已获准接流量且未确认摘流的运行实例的预热 ACK；校验失败、在服副本预热 NACK、异常失联或超时均使当前候选进入 `Failed`。已确认 `Draining` 的副本可退出当前门禁。失联本身不移除成员；后续发布在未知成员恢复或确认隔离/终止前保持阻塞，不把未知成员当作空组。新建或重启的副本可预加载，但须等预热终止并应用当时生效的版本才获准接流量。确认组内无人接流量时，可提交已通过静态校验的候选；新副本仍须本地预热后才能接流量。详见[同步契约](inferbraid-control-data-sync.md)。
- **提交与收敛分离**：预热门禁通过后，在同一 Store 事务中校验候选、`baseRevision` 和成员当前入流及会话代际下的预热确认，CAS 推进 `desiredRevision` 并记录 `Committed`。候选计划、门禁名单、期限和确认状态持久化；CP 接管继续同一份计划，旧会话的确认不能提交。重复提交同一发布 ID 只返回该发布状态。提交后数据面分别原子切换，报告 `appliedRevision`（新请求已切换）和旧版本排空状态；获准接流量的成员均已应用时记为 `Converged`，不必等待旧流排空。局部应用失败单独报告降级并持续协调；已在服务的副本可在端点与撤销期限内保留上一可用计划。允许在未收敛时提交更新版本；被替代且从未收敛的发布记为 `Superseded`。取消错误候选不改变生效指针，回滚已提交版本是一次新发布。自有 gRPC 协议借鉴 xDS 的 ACK/NACK，不承诺兼容；DP 不应用已知被更新提交替代的指令，缺少增量基线则获取完整快照。
- **配置与动态发现分流同步**：请求固定配置 revision 和发现绑定；动态端点按 `(Pool UID, 发现绑定 ID)` 保存当前权威状态，不进入配置历史与发布大事务。改变发现定义时新旧绑定可并存，旧计划不改读新绑定。同一绑定的写者接管只推进写者代际，失效的写者、落后的清单及已退役绑定不能重建端点。控制面从权威状态同步，变更通知只负责唤醒。每次上游尝试（包括复用连接）开始前复核本地最新的端点身份、可用性和撤销状态。
- **紧急撤销覆盖历史快照**：凭证版本和插件版本的撤销独立提交，持久保留，回滚不能重新启用已撤销版本。数据面收到后禁止以该版本开始新请求或新尝试；撤销指令可同时取消关联在途流。要求有界撤销窗口时，数据面从主动刷新发起时的本地单调时钟计算期限，仅在权威验证后续期；心跳、迟到消息或重连不会重置期限。超限停止接收受约束请求、禁止新尝试；有硬截止的路由还须在同一期限取消关联流。完整恢复及续期语义见[控制面与数据面同步契约](inferbraid-control-data-sync.md)。

### 2.4 组件分工与协作

| 组件 | 内部模块与职责 | 输入与输出 |
| --- | --- | --- |
| **Control Plane**（核心） | Admin API/RBAC、声明存储、配置编译器、发布协调器、快照分发与状态聚合。编译器把简洁配置和显式插件配置统一成执行计划，校验依赖、权限及协议能力 | 收到声明 → 存入 Store → 产出版本化快照 → 接收数据面状态并对外查询；不代理推理 |
| **Data Plane**（核心） | 入口与协议、请求生命周期内核、L1/L2、信号缓存、插件运行时、上游执行器、流式代理与收尾 | 收到快照和端点更新 → 预热并切换 → 接收推理请求并转发 → 上报生效状态、观测及用量；不直连 K8s 或配置 Store |
| **Operator**（可选） | Watch CRD、Secret 和端点发现对象；做增量协调、全量修复和状态回写，不做推理选路 | Kubernetes 声明和 Ready 端点 → Admin API；控制面状态 → CRD `.status` |
| **Dashboard 与 CLI**（可选客户端） | 管理网关记录、查看来源、发布差异与排障；不连接 Store，不写 CRD | Admin API 请求和状态；不参与推理转发 |
| **运行依赖**（按能力启用） | Store 持久化配置，制品仓库分发插件，外置插件服务提供业务策略；模型服务处理实际推理 | Store 由控制面访问；其他依赖按角色向数据面或控制面开放，不要求与网关同进程或同集群 |

组件按三条链路配合：

1. **配置链路**：Dashboard、CLI 或平台直接提交 Admin API；K8s 由 Operator 提交同一个 API。控制面校验候选，数据面预热并确认；控制面提交生效版本后，各数据面分别激活和回报。Dashboard 查询同一状态，Operator 用它回写 CRD，API 返回成功不等于请求已切流。
2. **推理链路**：客户端（可经 APISIX 原样透传）→ Data Plane 匹配入口并鉴权 → L1 选服务池 → L2 在该池选副本/组合（外部 API 池跳过 L2）→ 上游执行器 → 流式响应和收尾。Dashboard、Operator 和控制面不在这条同步链路上。
3. **信号与事件链路**：端点发现更新候选清单，数据面判定可达性和模型就绪，采集器异步更新负载与缓存视图；本地 L2 读取已就绪的标准信号。尝试结束后，网关将状态和上游报告的 Token 用量通过有界异步观测通道交给 `Observer`。默认选路不等待这些后台服务。

---

## 3. 微内核与全插件化体系

### 3.1 微内核职责（保持极简）

微内核不包含任何模型协议、推理引擎、路由算法或业务规则实现，只提供 **4 项通用基础设施**：

1. **管道编排器（Pipeline Engine）**：按固定阶段驱动插件链，统一提供**超时、熔断、`fail_open / fail_closed`、Shadow、Explain、请求与上游尝试的生命周期管理**。
2. **插件注册中心与版本运行时（Plugin Registry）**：按不可变键 `name@version` 管理所有插件，负责预检、制品哈希校验、后台编译/建连、各发布目标副本状态上报、RCU 原子切换与在途排空。
3. **RCU 快照与受控传输层**：维护内存不可变路由/池/端点快照；只向执行器提供绑定至已校验目标的传输句柄，负责流式背压和取消传播。
4. **控制面基础框架**：Admin API 鉴权、资源 Schema 校验、信封加密与快照分发通道。

### 3.2 九类标准插件接口（内置能力 = 官方默认插件）

网关提供 **9 类插件接口**；内置和外部扩展遵循相同阶段语义，具体权限和可用能力随载体而异：

```mermaid
flowchart LR
  subgraph Kernel["微内核：Pipeline Engine + Plugin Registry + RCU Snapshot"]
    direction LR
    P2["Auth<br/>入口基础鉴权"] --> P1["Protocol<br/>入口解码"] --> P3["L1<br/>路由授权后选池/准入"] --> P4["L2<br/>池内调度"] --> P5["Protocol / Transform<br/>上游编码与请求改写"] --> P9["UpstreamExecutor<br/>上游调用 / PD 交接"] --> Res["Protocol / Transform<br/>上游解码、响应改写与入口编码"]
    Res -.-> P6["Observer<br/>Token 用量/日志/Trace"]
  end

  P7["7. MetricsCollector<br/>引擎指标采集"] -.->|喂标准副本指标| P4
  P8["8. Store<br/>控制面存储"] -.->|持久化与同步| Kernel
```

| 插件类别 | 核心职责 | 官方内置插件（基于同一 SPI） | 典型外部扩展 |
| --- | --- | --- | --- |
| **1. `Protocol`** | 入口角色处理客户端编解码，上游角色处理供应商格式、模型映射及 `Usage` 提取；两者分别声明操作与协议能力。公共 `RequestMeta` 不包含完整正文 | `openai-chat`、`openai-responses`、`openai-embeddings`、`anthropic-messages`、`rerank`、`json-passthrough`、`passthrough` | 私有推理协议、音频/多模态 multipart 协议 |
| **2. `Auth`** | 校验调用方凭证，写入 `subject / attrs` 及可选的 `allowed_models` | `api-key`、`jwt`、`forward-auth` | 外部身份认证服务 |
| **3. `L1`** | `RequestAdmit` / `Match` / `Filter` / `Select` / `Admit` / `Failover`：执行每请求一次的请求级准入/排队，并在多个候选 `BackendPool` 间匹配、筛选、选池、池级准入、返回自定义 429 或按尝试结果触发回退 | `header-match`（灰度）、`weighted`（权重）、`failover`（回退）、`cel`（表达式路由） | 上下文分档、跨服务会话亲和、按调用方/属性键的请求级或池级配额与优先级队列 |
| **4. `L2`** | `Filter` / `Score` / `Pick` / `PostSchedule`：在单一 `BackendPool` 的多副本间选点 | `healthy`、`least-request`、`least-latency`、`prefix-cache`、`gpu-usage`、`session-sticky` | 业务自定义打分算法、精确 KV 块事件索引 |
| **5. `Transform`** | 路由前（`PreRoute`）、上游转发前（`Upstream`）或流式/非流式响应返回前改写允许访问的 Header 与 Body | `header-inject`、`body-patch` | 内容安全审核（有界滑动窗口）、敏感词脱敏、自定义 Header 注入；不能读取或覆盖上游凭证 |
| **6. `Observer`** | 异步消费授权且脱敏的 Token 用量、日志与追踪事件，不参与请求决策 | `prometheus`、`otel-trace`、`access-log`、`http-batch-sink` | 企业用量导出、审计归档、对接外部计费系统 |
| **7. `MetricsCollector`** | 采集或生成标准调度信号；将队列、负载、近似前缀和真实 KV 事件与打分逻辑解耦 | `vllm`、`sglang`、`generic-prom` | 自定义事件源、缓存索引与引擎信号 |
| **8. `Store`** | 控制面配置持久化、事务发布、乐观锁、查询索引与变更通知 | `sqlite`（单机）、`postgres`、`mysql`（生产推荐） | `etcd` / 其他定制持久化后端 |
| **9. `UpstreamExecutor`** | 用内核受控传输执行已校验的单端点或 Prefill/Decode 交接计划；不拥有客户端协议或重试策略 | HTTP/SSE 单端点执行器 | 引擎专用 PD 执行器 |

### 3.3 四种插件加载形态（对微内核透明）

微内核管道只依赖统一 Go SPI，不同载体的外部扩展通过标准 `Adapter` 接入，按性能、状态与运维需求选用：

```mermaid
flowchart TB
  SPI["微内核统一插件接口（Go SPI）"]

  M1["1. Go 原生插件（编译注册）<br/>init() 注册，零序列化开销<br/>适用：官方内置插件 & 社区生态模块"]
  M2["2. 进程内 WASM 热插件（纯 Go wazero，无 CGO）<br/>按 name@version 后台编译，限制执行时间与内存<br/>适用：通过开销验收的 L2 批量打分、轻量 L1、Transform"]
  M3["3. 外置 gRPC / UDS 热插件（进程外）<br/>任意语言、可直连 Redis/DB、独立发版重启、崩溃隔离<br/>适用：复杂有状态 L1 准入配额、定制鉴权、用量导出"]
  M4["4. CEL 表达式热插件（毫秒编译）<br/>免开发免发版，随路由动态下发<br/>适用：按 Header / Subject / Attrs / Priority / Token 长度条件分流"]

  M1 --> SPI
  M2 -->|WasmAdapter| SPI
  M3 -->|GrpcAdapter| SPI
  M4 -->|CelAdapter| SPI
```

> **明确不采用 Go 原生 `plugin`（`.so`）**：避免强 CGO 依赖、编译器/依赖版本严格锁死、无法卸载导致的内存泄漏以及插件 panic 拖垮主进程的风险。

### 3.4 热更新生命周期与生产护栏

```mermaid
flowchart LR
  Reg["注册不可变版本<br/>foo@v1.3.0"] --> Shadow["可选：发布 Shadow 挂载<br/>保留旧 active，验证决策差异与耗时"]
  Reg --> Prep["提交新版 active 候选<br/>目标发布组预热与确认"]
  Shadow --> Prep
  Prep -->|未通过门禁| Block["候选失败，保留生效 revision"]
  Prep -->|通过门禁| Swap["提交生效 revision<br/>数据面分别 RCU 原子切换"]
  Swap --> Drain["旧版本排空<br/>在途流用旧版本完成后回收"]
```

核心护栏：
- **不可变版本**：挂载点可同时引用 `active` 与 `shadow`。WASM 使用固定摘要；gRPC 版本应绑定独立部署地址并校验服务版本，旧版服务保留到在途请求排空。Go 模块编译时注册，仅已注册实现的参数和挂载可热更新；Store 是启动期扩展，不参与请求级热替换。
- **激活与收敛**：插件挂载（包括增加或移除 Shadow）作为完整配置 revision 发布，增量只是传输方式。按 §2.3 完成预热、提交和逐副本原子切换，不承诺全局瞬时一致。回滚使用新 revision 重新发布已知可用配置，仍遵循相同门禁。
- **无副作用 Shadow**：只向支持试运行的决策插件传入受限视图，使用独立、有界执行预算，不发真实上游请求、不扣配额、不占租约、不修改会话或缓存。不能提供无副作用模式的插件不进入 Shadow。
- **显式失败策略**：鉴权与准入类配 `fail_closed`（异常拒绝）；打分与偏好类配 `fail_open`（超时跳过并退回默认策略）。
- **严格超时与熔断**：为每个阶段设定独立 deadline（如 L1 外置插件 `30ms`、L2 打分 `5ms`），连续失败自动熔断并半开探测。
- **有状态租约防泄漏**：外置 `L1Admit` 并发租约协议强制携带 `lease_id`，支持续期、幂等释放及 TTL 回收。跨池时主动释放旧池租约，正常结束或客户端断连时释放仍持有的租约，异常崩溃由 TTL 兜底。硬并发限制下无法续期时，不得以失效租约继续发起尝试；租约到期时取消关联的在途上游请求。
- **插件状态交接**：可重建的状态按版本隔离并预热；要求跨版本连续的粘性映射和准入配额状态经独立版本化接口访问，共存版本须兼容相同状态格式，否则拒绝激活。旧请求和已取得的租约仍由其原版本收尾；旧外置服务不可在旧流排空前下线。插件服务自身重启与状态迁移见[滚动升级与无损排空契约](inferbraid-upgrade-contract.md)。

### 3.5 插件组合与运行权限

- **过滤只能缩小候选集**，多个过滤器取交集；插件失败后是否跳过按挂载配置处理，身份、授权、能力、可达性等内核硬约束从不跳过。强制鉴权和准入失败拒绝请求；可选插件只能切换到发布时声明的降级方案。
- **每个挂载点只有一个最终选择器**。L2 打分插件按候选 ID 返回有限数值，遵循统一的 `[0,1]` 范围和“越大越优”方向；默认选择器按非负权重归一化加权，但为避免多数据面副本在秒级指标采集延迟下同时把流量打向单一高分副本（惊群效应），默认 `Pick` 采用抗惊群策略：**Top-K 加权随机 / Power-of-Two Choices** 叠加**数据面本地乐观在途计数惩罚**（在下次指标更新前对刚选中副本临时降权）；强前缀缓存亲和等场景可显式切换为“确定性取最高分”（并列时按请求 ID 和候选 ID 稳定散列）。非法输出按插件失败处理；最终结果由内核复核。准入和 `PostSchedule` 产生的副作用必须登记可幂等释放的句柄；后续阶段失败时按逆序清理，超时/丢响应场景以幂等请求标识和租约 TTL 兜底。
- **Go SPI、WASM ABI、gRPC 共享阶段语义，不共享进程权限**。原生 Go 仅部署方信任的代码可编译进程；WASM 默认无直接网络、文件访问，通过授权 Host ABI 取限量数据；外置插件用独立身份和受限网络访问，RPC 仅发送该挂载点所需字段。鉴权插件仅接收其所需的调用方凭证；上游凭证由内核在目标校验后交给传输层，不暴露给路由、改写、观测或 Shadow 插件。插件自身凭证与上游凭证分离。WASM 制品在发布预检时除校验 `sha256` 外，还校验允许的制品源白名单及可选的制品签名，防止信任链被绕过。

---

## 4. 核心领域模型（5 个正交对象）

所有配置对象均归属于 **`namespace`**（默认 `default`），跨命名空间引用须显式授权。发布为目标 **`releaseGroup`**（默认 `default`）指定入口范围，并固化依赖版本；数据面副本通过经授权的运行身份归组。`releaseGroup` 是发布预热、提交收敛与凭证授权的运行边界，不是资源命名空间。

```mermaid
flowchart LR
  Entry["1. Entry（入口）<br/>路径前缀 / 匹配模式 / Protocol / Entry 插件链"]
  Route["2. ModelRoute（L1 逻辑模型路由）<br/>对外 model 名 / L1 插件链 / 候选 Target"]
  Pool["3. BackendPool（L2 后端服务池）<br/>自有部署 Endpoints 或外部 API<br/>上游改名 / MetricsCollector / L2 插件链"]
  Plugin["4. PluginVersion（不可变热插件版本）<br/>name@version · 类别/载体/制品/默认治理参数"]
  Cred["5. Credential（只写不读密钥）<br/>信封加密存储 · 供 Pool/PluginVersion 引用"]

  Entry -->|1:N| Route
  Route -->|N:M 带权重与回退| Pool
  Pool -->|引用| Cred
  Plugin -.->|挂载到各阶段| Entry
  Plugin -.->|L1 插件链| Route
  Plugin -.->|L2 插件链| Pool
```

### 4.1 `Entry`（入口）
- 原生隔离命名空间：不同 `Entry` 下可配置同名 `model` 互不冲突。
- 支持三种匹配模式：`by_model`（单模型与多模型中转站统一）、`by_path`（无调用方 `model` 的自定义 JSON 接口）、`passthrough`（非 JSON 透传）。
- 配置默认 `Protocol` 插件（支持按路径自动识别或显式指定）、入口级 `Auth` / `Observer` 插件链及公共 `sessionHeader`（供 L1 跨服务亲和与 L2 `session-sticky` 复用）。启用鉴权时，一个主认证挂载点确定 `subject`，后续阶段仅校验身份、补充获准的 `attrs` 或缩小权限；冲突不得覆盖。Stage 0 执行 `Entry`/`ModelRoute` 访问策略，并合并 `allowed_models` 的限制；空列表不同于未提供列表，见[插件契约](inferbraid-plugin-contract.md)。
- 按监听器、请求 Host、规范化路径匹配；入口前缀按路径段边界比较最长匹配。同一发布组中无法按优先级消歧的重叠规则拒绝发布，即使来自不同 namespace。`by_path` 在入口内选择最具体的路径规则（精确匹配优先于前缀，再取最长前缀），不读取正文 `model` 来选路；`passthrough` 同样按路径选路且不要求正文可解析。`by_model` 解析协议规定的模型字段，缺失返回 `400`，未知或不可见模型返回 `404`，不偷偷落到其他模型。未匹配入口或路径返回 `404`。

### 4.2 `ModelRoute`（L1 逻辑模型路由）
- 归属于某条 `Entry`；`by_model` 以对外逻辑模型名（如 `qwen`）为路由键，`by_path` 和 `passthrough` 以路径规则引用的内部 `routeKey` 为路由键。
- `l1Pipeline` 依次执行 **Match → Filter → Select → Admit**（池级准入），回退策略在上游尝试结束后执行；请求级限流与排队由 `L1.RequestAdmit` 挂载在 `Entry` 或 `ModelRoute` 上，在路由级授权之后、选池之前每请求只执行一次。插件可在兼容阶段编排；`grayRules`、`targets[].weight`、`failover` 可编译到相应阶段，不能覆盖准入或和同阶段的显式配置重复声明。插件只可引用已授权的 Pool 或 Endpoint ID，内核校验最终选择。L2 外置打分以候选列表为单位批量调用。
- `targets` 支持混挂自有 `BackendPool` 与外部 `BackendPool`（支持 `weight: 0` 仅作故障回退或高上下文兜底）。
- **优先级与兼容性**：先做模型级授权；`Match` 只生成灰度等偏好，`Filter` 强制校验协议、请求能力、地域和候选可用性，`Select` 再按显式灰度、有效会话粘性、权重依次择优；偏好目标不合法则继续下一优先级。`weight: 0` 不参与常规分流、灰度或粘性，仅可由显式回退或能力兜底规则选择。`Admit` 拒绝默认终止请求，不能借回退绕过强制准入。候选能力包括上下文窗口、工具调用、流式支持和协议兼容性；同一对外模型名不代表不同上游可互换。按身份做灰度应使用鉴权后的可信属性，普通来访 Header 只作不涉及授权的分流信号。
- **状态绑定不是粘性**：`sessionHeader` 只是偏好；请求引用上游保管的会话或响应状态时，正常调度和回退均受已验证的状态归属约束。网关维护的绑定须在向客户端下发引用前建立，并可跨 DP 解析。没有同域访问或已完成迁移的证明，不能换到不持有该状态的目标。

### 4.3 `BackendPool`（L2 后端服务池）
- **`self_hosted`（自有部署）**：持有 `upstreamModel`、`credentialRef`（或显式 `upstreamAuth: none`）、`metricsCollector` 插件（`vllm` / `sglang` / 自定义）、默认 `workloadPort`、能力 `attributes`（如 `context_window`、`cluster_id` 供 L1 插件读取）、**专属 `l2Pipeline`（per-Pool 独立调度策略）**、`endpoints`、`pathRewrite` 及可选主动 `healthCheck`。
- **`external`（外部模型 API）**：持有 HTTPS `baseURL`，按协议与目标配置可选的 `upstreamModel`、`credentialRef`（或显式 `upstreamAuth: none`）、`pathRewrite`、`attributes`，跳过 L2 调度。对两类池统一执行凭证边界：声明 `credentialRef` 但受管凭证缺失时拒绝请求；未声明凭证时必须显式配置 `upstreamAuth: none` 才允许匿名上游，避免误配裸奔。
- 两类池均可绑定上游协议适配器。发布时验证入口操作、上游适配组合、目标池和执行计划能否组合；运行时必需能力未知不视为支持，见[推理协议与能力匹配契约](inferbraid-inference-protocol.md)。
- **上游路径拼接与出口防 SSRF**：客户端路径剥离 `Entry.pathPrefix` 后，默认直接拼接到目标 `baseURL`（或自建端点根地址）；供应商接口路径前缀异构时（例如 `baseURL` 已含 `/v1` 或自定义版本段），通过池级 `pathRewrite`（剥离前缀 / 替换前缀 / 协议标准路径映射）消除重复或错配路径。控制面与数据面均对 `external.baseURL` 及静态 `endpoints` 实施出口目标校验：默认禁止环回、链路本地、云元数据服务及控制面 Admin API 网段，内网自建地址须经全局允许的 CIDR/域名白名单显式放行。
- **跨环境后端统一适配**：

| 后端部署形态 | 配置入口 | 端点发现方式 | 凭证管理 | 健康状态来源 |
| --- | --- | --- | --- | --- |
| 同集群 K8s | CRD + Operator | `k8sSelector`（Label，可选 `pdGroup`）或 `k8sService`（Watch `EndpointSlice` 取逐个 Pod IP） | Operator 读取 K8s `Secret` 同步至 `Credential` | kubelet Readiness |
| 跨集群 K8s 平台 | Admin API 或 CRD + Operator | 受授权的平台同步器经 Admin API 更新绑定清单、处理观测轮次；CRD 也可声明静态端点 | `Credential` 资源 | 平台仅同步 Ready Pod + 可选主动探活 |
| 物理机 / 虚拟机 / Docker | Dashboard / Admin API / CLI | 静态 `endpoints` 列表 | `Credential` 资源 | 网关内置主动 `healthCheck` |
| 外部商用 API | Dashboard / Admin API / CRD | `kind: external` + `baseURL` | `Credential` 资源 | 被动熔断 + L1 故障回退 |

- **发现不等于可用**：端点声明包含稳定身份与实例代际、可拨号地址和部署组可达范围。跨集群可用直连地址或可路由的服务/代理地址；若策略要选具体副本，转发通道须保留实例寻址，只有聚合地址时按一个逻辑目标处理。数据面结合发现就绪、适配器的模型就绪信号与连接健康，排除不可达、未加载目标模型或摘流的端点。指标过期时只降级偏好分数，不能用陈旧信号放宽硬条件。
- **动态发现的有效期**：发现源按绑定和写者代际提交完整清单。`maxStaleness` 从 DP 发起后台刷新时计算；只有与该刷新关联、由当前写者领取后完成的新观测才能续期，主动推送或转发旧清单不能续期，见[同步契约](inferbraid-control-data-sync.md)。超时后不再发起新尝试，已建立的流不因此被取消；优先可用的合法备用池，否则返回 `503`。池可显式选择在发现中断时沿用最后一份清单，此模式仍执行本地健康检查，但不承诺有界摘流时间。静态端点随配置发布，不使用动态发现有效期。
- **L2 返回结构化执行计划**：常规计划指定单一 Endpoint；PD 计划指定 Prefill/Decode 角色、各实例 ID/代际和受校验的交接描述。L2 不拨号；`UpstreamExecutor` 声明支持的协议、能力和计划类型，在内核提供的受控传输上执行计划。内核验证各角色同池、兼容且可达，绑定凭证和已授权的实际目的地，统一管理超时、取消和释放。缺少兼容执行器时拒绝发布；角色标签只是发现条件。
- **池内选点只执行一次**：同一 Pool 配置本地 L2 调度或委托 EPP 二选一。EPP 委托需要单独支持 `ext_proc` 交互，不等同于 Operator 能翻译 `InferencePool`。EPP 结果仍由内核按该池的候选范围校验；超时执行声明的失败策略，不隐式再跑另一套 L2。
- **标准调度信号**：包含来源、采样时间、有效期和实例代际；近似前缀是偏好信号，不等同真实 KV 命中。缓存索引按模型版本、实例代际和允许共享的缓存域隔离；信号缺失或过期时用仍新鲜的负载信号降级，不放宽候选硬条件。

### 4.4 `PluginVersion`（不可变插件版本）
- 合并为单一不可变对象 `name@version`，自包含插件类别、运行载体（`builtin` / `wasm` / `grpc` / `cel`）、制品地址 + `sha256`（WASM）或服务端点（gRPC/UDS）或表达式（CEL），以及默认治理策略（超时、熔断、`failurePolicy`）。支持多版本并存；在 `Entry` / `ModelRoute` / `BackendPool` 的挂载点上可按需覆盖超时和失败策略。不是所有类别都支持所有载体；执行器载体须实现受控传输、流式背压和取消契约。

### 4.5 `Credential`（独立密钥对象）
- **管理面只写不读**：Admin API 写入后以不可变版本保存，使用信封加密持久化；`GET` 与 Dashboard 仅返回版本、状态和脱敏元信息。配置快照只含凭证引用和解析出的具体版本，不含明文；快照预览、诊断和状态同样不返回密钥。
- **运行时交付**：控制面通过与 Admin API 分离的内部凭证通道，基于 mTLS 数据面身份、发布组/作用域和版本分配授权交付。副本只可领取用于其预热候选、生效配置或尚未排空配置的已授权版本；控制面解封后经认证加密通道交付，数据面仅在受控运行时内存持有可用密钥，不落入普通快照缓存或日志。预热阶段准备相应版本；请求热路径不向控制面取密钥。上游凭证由内核在校验最终目标及撤销状态后注入，不交给路由、改写、观测或 Shadow 插件；插件自身凭证走独立授权。
- **轮换与回滚**：轮换不修改引用它的 `BackendPool`，但生成新凭证版本并通过新配置 revision 绑定、预热和激活；写入新版本不等于已经生效。新请求使用其副本已应用的 revision；同一请求的重选和跨池回退按其固定 revision 解析各目标的凭证版本，不动态切到“最新版本”。计划轮换需由上游保留新旧密钥并行窗口直至旧版本排空，否则不承诺旧请求或重试成功。旧版本排空后可回收本地副本；紧急撤销优先于所有快照，回滚不能重新分发或使用已撤销版本。缺少可用凭证的尝试不得发包。

---

## 5. 全链路请求管道与关键语义

```mermaid
flowchart TB
  Req[客户端请求] --> S0["Stage 0 · 匹配入口 → 基础鉴权与请求大小限制 → 入口解码及可选 PreRouteTransform → 路由级授权"]
  S0 --> Gate["L1.RequestAdmit · 请求级限流与排队（每请求一次）"]
  Gate --> S1["Stage 1 · 对已匹配路由执行 L1<br/>Match → Filter → Select → Admit（池级）"]
  Gate -->|拒绝 / 排队超时| Reject
  S1 -->|拒绝 / 排队超时| Reject["返回插件指定状态码（如 429 + 原因码 + Retry-After）"]
  S1 -->|选定 Pool| Type{self_hosted?}
  Type -->|是| S2["Stage 2 · L2 副本调度插件链（BackendPool 级）<br/>L2Filter → L2Score → L2Pick → L2PostSchedule（支持 Shadow）"]
  Type -->|否 external| PreUp["Stage 3a · 上游编码与改写 → 复核授权、预算和目标 → 注入凭证"]
  S2 -->|选点成功| PreUp
  S2 -->|无候选 / 容量不足 / 插件故障| Attempt
  PreUp --> Proxy["Stage 3b · UpstreamExecutor 执行计划（四段超时）<br/>解析上游用量与事件 → 有界响应改写 → 入口编码"]
  Proxy --> Attempt["结束本次上游尝试 · 释放端点预留"]
  Attempt -->|释放旧池租约后允许跨池回退| S1
  Attempt -->|保留有效池租约 同池重新预留端点| S2
  Attempt -->|请求结束| Fin["Stage 4 · 请求收尾与事件投递"]
  Reject --> Fin
```

### 必须守住的 6 条数据面语义

1. **统一协议视图**：`L1` / `L2` 面向最小的 `RequestMeta` 工作；入口和上游适配器按版本化操作族交接内容和响应事件。核验协议方向和特性后才允许跨协议转换，不要求用一个结构统一承载所有报文。
2. **重试的发送、提交与重放缓冲边界**：同池重选和跨池回退共用尝试预算和请求剩余时间。可重放请求体受 `maxReplayBufferBytes` 约束；超过上限时，仅在适配器和所有必需检查支持流式处理的情况下单次转发，否则在发包前拒绝。默认只有执行器和受控传输能证明所有上游步骤都未发送请求头或请求体（`upstream_not_sent`）、请求体可重放且预算未耗尽时，才可经策略重试。已发送或发送状态不明（例如写入中断、PD 任一角色可能已执行）、上游 `429` 或 `5xx` 均不默认重试；仅在协议与目标具备覆盖该重试范围的可验证幂等保障时，可经显式策略放开。传输层不能绕开内核隐式重试推理请求。最终响应头、响应正文或 SSE 数据一旦提交给下游，便不再发起任何重试，即使尚未写出首个有效 Token；这时按协议结束或中断原流，不改写 HTTP 状态码。每次上游尝试按所选目标重新改写、验证和注入凭证；凭证缺失的尝试不得发包，无合法替代目标时返回 `503`。调用方的鉴权令牌不传给上游。
3. **改写安全与流式响应拦截**：`PreRouteTransform` 在入口解码后、路由级授权与准入前运行；会影响分档、能力匹配或预算的修改必须重新提取有效特征。选池后的上游编码和改写不得突破已授权语义、准入预算或池级硬约束；无法复核时不发送。流式响应改写采用有界窗口，不做整流缓冲；响应已提交后才拦截时，按协议发出终止/错误事件或直接关闭流，不改写 HTTP 状态码。
4. **推理上游四段超时**：为适配长思考与长上下文流式推理，上游执行区分四类独立超时——`connectTimeout`（建连超时）、`firstTokenTimeout`（首有效内容/TTFT 超时）、`streamIdleTimeout`（SSE Chunk 间最大空闲超时）与 `requestTimeout`（整请求最大时长）。未提交下游响应头前触发超时返回 `504`（满足重放条件且确认 `upstream_not_sent` 时可按策略重试）；已提交 SSE 响应后触发空闲或整请求超时，取消上游连接并按协议终止流，记录超时原因码。
5. **协议定义 Token 用量与别名语义**：`estimated_input_tokens` 只供调度与准入；标准 `Usage` 来源于上游报告，字段按协议能力提供，包括输入、输出、总 Token 及可选缓存命中等明细。字段未报告和显式报告 `0` 必须可区分，明细的包含关系由适配器定义，不跨协议推算或叠加。非 Token 接口或上游未返回用量时不强造数值。适配器声明字段是累计量还是增量，以及何时视为最终用量；累计字段保留最后有效值、不重复累加，未收到最终用量时保留已观测值并标记为部分。OpenAI 兼容 Chat 只对确认支持的上游注入 `stream_options.include_usage`；Chat/Embeddings 返回给调用方的 `model` 恢复对外别名，事件同时记录真实上游模型。其他协议按各自契约处理；透传默认不改写。
6. **收尾、事件投递与端点摘流**：结束或断连触发取消和幂等收尾；进程崩溃由租约 TTL 兜底。每个尝试的用量事件包含稳定事件 ID、请求 ID、尝试 ID、命名空间、`entry_id`、对外模型、上游模型、Pool、尝试结果，以及 `Usage` 与完整性状态（完整、部分、缺失或不适用）。重试的事件分别发出，不把失败尝试的 Token 混入客户端响应的 `Usage`。用量与其他观测走有界异步通道，积压或插件故障允许丢弃并计数，不阻塞流式响应或改变推理准入，不承诺持久保存和无丢失。若扩展需要可审计账单或完整交付，插件和下游系统自行实现持久化、幂等和对账，并在必要时补接权威用量来源，不能把网关观测流当作唯一账本。端点快照构造完整候选表后原子切换；每次上游尝试前以本地最新清单复核端点（复用连接也不例外），已知摘除、身份/代际已变或超出发现有效期的端点不得接新尝试，Pod UID/进程代际/地址变更时不沿用旧 KV 状态。显式清空后该池不接新流量，无合法备用池返回 `503`；在途流保留已建立连接，但实际后端退出仍可能中断。

**准入与过载**：入口/路由级请求限流与排队由 `L1.RequestAdmit` 承载（支持内置本地策略或外置共享租约插件），在模型授权之后、L1 选池之前执行，每请求只执行一次；`L1.Admit` 获取池级并发租约，`L2.PostSchedule` 可对本次尝试的目标端点作容量预留，默认不再叠加一层独立队列。限制须注明单数据面、单池或跨数据面全局作用域；全局硬配额需要共享租约服务，不以各副本本地计数冒充。队列按配置的隔离键（如 `subject`、`entry_id` 或 `attrs` 字段）隔离并受长度与等待预算限制；超额返回 `429`，依赖不可用或无合规目标返回 `503`。

**重选与租约生命周期**：每次尝试结束先幂等释放端点预留。同池重选保留仍有效的池级租约，排除失败端点，仅重新执行 L2 并为新端点预留；没有有效池租约不得直接回到 L2。跨池回退排除已耗尽的池，先释放旧池租约，再选新池并重新执行其 `Admit`；不重复扣取请求级额度。请求结束或取消时按端点、池、请求的顺序释放仍持有的资源，已消耗的限流额度是否返还由对应准入策略定义。无合规端点时，合法回退耗尽返回 `503`；有合规端点但容量不足，合法尝试耗尽返回 `429`。插件错误先执行声明的降级策略，否则为依赖失败（`503`），仅在显式策略允许时可回退。强制鉴权、授权与业务准入拒绝不回退。

---

## 6. 标准接入方式与配置示例

### 6.1 核心 Admin API（供 Dashboard、外部平台、CLI 与 Operator 统一调用）

| 资源 | 标准 REST 接口（同时提供等价 gRPC；`{ns}` 默认 `default`） | 说明 |
| --- | --- | --- |
| `Credential` | `PUT / GET(脱敏) / DELETE /admin/v1/namespaces/{ns}/credentials/{name}` | 写入新版本和查询脱敏元信息；轮换随配置发布，删除不是紧急撤销 |
| `PluginVersion` | `PUT / GET / DELETE /admin/v1/namespaces/{ns}/plugins/{name}/versions/{ver}` | 注册不可变插件版本，查询各副本编译/连接状态 |
| `BackendPool` | `PUT / GET / DELETE /admin/v1/namespaces/{ns}/pools/{name}` | 管理服务池、L2 插件链、指标采集插件、路径改写与主动探活 |
| 发现绑定与写者 | `GET /admin/v1/namespaces/{ns}/discovery-bindings` · `PUT /admin/v1/namespaces/{ns}/discovery-bindings/{bindingID}/writer` | 按 `poolUID` 或池名查询获授权的绑定；由授权管理方按 `poolUID` 与预期代际授予、交接写者权限，不依赖当前草稿 `{name}` |
| `Endpoints` 与观测 | `PUT /admin/v1/namespaces/{ns}/discovery-bindings/{bindingID}/endpoints` · `POST /admin/v1/namespaces/{ns}/discovery-bindings/{bindingID}/observations/claim` | 当前写者直接按不可变 `bindingID` 发布完整 Ready 清单、领取观测轮次或报告同轮观测未变；校验 Pool UID、写者代际及版本，不触发配置发布，草稿删改不影响在用绑定 |
| `Entry` | `PUT / GET / DELETE /admin/v1/namespaces/{ns}/entries/{id}` | 管理入口路径、匹配模式、协议、唯一 `sessionHeader` 与入口插件链 |
| `ModelRoute` | `PUT / GET / DELETE /admin/v1/namespaces/{ns}/entries/{id}/routes/{key}` | `key` 为对外 `model` 或内部 `routeKey`；管理 L1 插件链与候选池 |
| 发布与撤销 | `POST /admin/v1/releases` · `GET /admin/v1/releases/{id}` · `POST /admin/v1/revocations` | 指定 `releaseGroup`（默认 `default`）与 `baseRevision` 提交依赖闭合批次；查询副本生效进度；独立撤销凭证或插件版本 |
| 发布预览 | `POST /admin/v1/releases/preview` | 只编译和校验候选配置，返回执行计划差异及依赖错误，不发布、不转发 |
| 摘流与交接 | `POST /admin/v1/withdrawals` · `GET /admin/v1/withdrawals/{id}` · `PUT /admin/v1/withdrawals/{id}/ingress-confirmation` · `PUT /admin/v1/withdrawals/{id}/termination-confirmation` | 部署方创建、查询摘流；获授权的入口控制方提交入口确认，可信运行平台可提交实例终止证明。入口确认、DP 停收及排空分别记录，不用 readiness 代替 |
| 状态与诊断 | `GET /admin/v1/status` · `GET /admin/v1/snapshot` · `POST /admin/v1/diagnostics/explain` · `GET /metrics` | 聚合发布组与副本健康态、按授权命名空间导出快照及受权诊断。当前 Admin 快照的声明内容未脱敏，以响应中的 `redacted` 为准 |

**`PUT /admin/v1/namespaces/default/entries/entry-12/routes/qwen` 请求示例**（更新已有对象时另带 `If-Match`；用于演示非授权性质的客户端 Header 分流，生产中的身份灰度应匹配鉴权属性）：

```json
{
  "model": "qwen",
  "l1Pipeline": {
    "match": [{
      "active": "header-match@builtin",
      "params": { "header": "x-test-user", "exact": "alice", "target": "qwen-38-prod" }
    }],
    "select": { "active": "weighted@builtin" },
    "admit": [{
      "active": "context-quota-admission@v1.2.0",
      "params": { "reserveOutputDefault": 20480 }
    }],
    "failover": {
      "active": "failover@builtin",
      "params": { "maxAttempts": 2, "retryOn": ["upstream_not_sent"] }
    }
  },
  "targets": [
    { "pool": "qwen-35-prod", "weight": 70 },
    { "pool": "qwen-38-prod", "weight": 30 },
    { "pool": "ext-qwen-max", "weight": 0 }
  ]
}
```

### 6.2 K8s CRD + 独立 `inferbraid-operator`

K8s 集群安装独立的 `inferbraid-operator` 后，用 `apiVersion: inferbraid.com/v1alpha1` 声明资源。Operator 自动读取授权范围内的 `Secret`、Watch 同集群 `Pod`/`EndpointSlice`，通过受认证的 Admin API 同步，由服务端记录 `source: crd`，并把网关真实运行状态回写到 CRD 的 `.status.conditions`。

```yaml
# 1. 注册不可变 WASM 热插件版本（制品不进 Store，仅存 URL、sha256 与默认治理参数）
apiVersion: inferbraid.com/v1alpha1
kind: PluginVersion
metadata:
  name: custom-kv-scorer-v1.2.0
  namespace: default
spec:
  plugin: custom-kv-scorer
  category: l2
  runtime: wasm
  version: v1.2.0
  source:
    url: https://artifacts.example.com/plugins/custom-kv-scorer-v1.2.0.wasm
    sha256: "0c6d9db4b613338db654d895bf98c21bb4ff3dd8b1cf7f328af982b817b66dd20"
  timeout: 5ms
  failurePolicy: fail_open
---
# 2. 同集群 K8s BackendPool（支持 Label 选 Pod 或 Service 选 EndpointSlice）
apiVersion: inferbraid.com/v1alpha1
kind: BackendPool
metadata:
  name: qwen-35-prod
  namespace: default
spec:
  kind: self_hosted
  metricsCollector: sglang@builtin
  upstreamModel: Qwen3.5-32B
  workloadPort: 80
  credentialSecretRef:                  # Operator 同步为网关 Credential，不在 Pool 中暴露明文
    name: qwen-35-credentials
    key: api-key
  attributes:
    context_window: "32768"
    cluster_id: cls-sh-01
  discovery:
    maxStaleness: 30s                   # 相对 TTL；数据面以单调时钟度量，按刷新频率和摘流预算设置
    k8sSelector:                        # 参考 Kthena，直接按 Label 选择同集群 Ready Pod
      namespace: ai-infer
      matchLabels:
        app: qwen-35-prod
      # pdGroup:                        # 可选：PD 分离角色标签
      #   groupKey: pd-group
      #   prefillLabels: { role: prefill }
      #   decodeLabels:  { role: decode }
    # 或改用已有 Service（二选一，Operator Watch EndpointSlice 取逐个 Pod IP）：
    # k8sService: { namespace: ai-infer, name: qwen-35-prod-svc, portName: http }
  l2Pipeline:                           # 全插件化 L2 调度链（每个 Pool 独立，复用 Entry.sessionHeader）
    filters:
      - active: healthy@builtin
      - active: least-request@builtin
        params: { maxWaitingRequests: 10 }
    scorers:
      - active: prefix-cache@builtin
        weight: 2
      - active: gpu-usage@builtin
        weight: 1
      - active: custom-kv-scorer@v1.2.0
        weight: 1
      # - active: session-sticky@builtin  # 可选：复用 Entry.sessionHeader 做副本粘性
        # weight: 2
---
apiVersion: inferbraid.com/v1alpha1
kind: BackendPool
metadata:
  name: qwen-38-prod
  namespace: default
spec:
  kind: self_hosted
  upstreamModel: Qwen3.8
  workloadPort: 80
  upstreamAuth: none                    # 未配置凭证时显式声明允许匿名上游
  discovery:
    maxStaleness: 30s
    k8sSelector:
      namespace: ai-infer
      matchLabels: { app: qwen-38-prod }
---
# 3. 外部商用模型 API（可与自有部署混挂在同一 ModelRoute 下）
apiVersion: inferbraid.com/v1alpha1
kind: BackendPool
metadata:
  name: ext-qwen-max
  namespace: default
spec:
  kind: external
  baseURL: https://dashscope.example.com/compatible-mode
  upstreamModel: qwen-max
  credentialSecretRef: { name: dashscope-credentials, key: api-key }
  attributes:
    context_window: "131072"
---
# 4. 入口与多模型中转路由（提供简洁语法糖，底层自动编译为 L1 插件链）
apiVersion: inferbraid.com/v1alpha1
kind: Entry
metadata:
  name: entry-12
  namespace: default
spec:
  pathPrefix: /entry/ent-qwen01
  matchMode: by_model                   # by_model | by_path | passthrough
  sessionHeader: x-session-id           # 唯一声明点，供 L1 亲和与 L2 session-sticky 共用
  observerPlugins:
    - active: prometheus@builtin
---
apiVersion: inferbraid.com/v1alpha1
kind: ModelRoute
metadata:
  name: entry-12-qwen
  namespace: default
spec:
  entryRef: entry-12
  model: qwen
  grayRules:                            # 语法糖 → 自动展开到 l1Pipeline.match（此处为演示分流，不代表可信身份）
    - name: alice-canary
      match: { headers: { x-test-user: { exact: alice } } }
      target: { pool: qwen-38-prod }
  l1Pipeline:                           # 与 Admin API 一致的阶段结构，可与非冲突语法糖组合
    admit:
      - active: context-quota-admission@v1.2.0
        params: { reserveOutputDefault: 20480 }
  targets:                              # 语法糖 → 自动展开为 weighted@builtin
    - pool: qwen-35-prod
      weight: 70
    - pool: qwen-38-prod
      weight: 30
    - pool: ext-qwen-max
      weight: 0
  failover:                             # 语法糖 → 自动展开为 failover@builtin
    maxAttempts: 2
    retryOn: [upstream_not_sent]
```

上例是配置契约示例。实际部署需提供示例中的 Secret，注册 `context-quota-admission@v1.2.0`，并把示例 WASM 地址与摘要换成实际制品。开启 Shadow 前先注册对应版本；Shadow 挂载也要经过候选预热和激活（见 §7.2）。示例省略鉴权配置，部署时须补齐：公网 Entry 须配置主认证，受信测试入口可显式启用匿名模式。

**无 `model` 的自定义 JSON 接口**：入口用精确路径规则指向内部路由键 `classify`，调用 `POST /entry/custom/classify`，正文可为 `{"text":"hello"}`。`model` 是 `by_model` 路由键；`by_path` 使用内部 `routeKey`，不用伪造模型名。`json-passthrough@builtin` 校验受限 JSON，但不要求或注入 `model`；如果接口不解析正文，改用 `passthrough`。

```yaml
apiVersion: inferbraid.com/v1alpha1
kind: Entry
metadata:
  name: custom
  namespace: default
spec:
  pathPrefix: /entry/custom
  matchMode: by_path
  protocol: json-passthrough@builtin
  pathRules:
    - exact: /classify
      routeRef: classify
---
apiVersion: inferbraid.com/v1alpha1
kind: ModelRoute
metadata:
  name: custom-classify
  namespace: default
spec:
  entryRef: custom
  routeKey: classify
  targets:
    - pool: classifier
      weight: 100
---
apiVersion: inferbraid.com/v1alpha1
kind: BackendPool
metadata:
  name: classifier
  namespace: default
spec:
  kind: external
  baseURL: https://classifier.example.com
  upstreamAuth: none
```

Admin API 等价配置分别 `PUT /admin/v1/namespaces/default/entries/custom`、`PUT /admin/v1/namespaces/default/entries/custom/routes/classify` 和 `PUT /admin/v1/namespaces/default/pools/classifier`，提交与各自 `spec` 等价的 JSON（路由的 `entryRef` 由 URL 确定），作为一组发布。去掉入口前缀后，上游路径为 `/classify`。

> 跨集群或非 K8s 后端的 `BackendPool` 直接通过 Admin API / Dashboard（或 CRD `discovery.endpoints`）声明静态端点与 `healthCheck`，与上述 K8s 后端共享完全一致的 L1/L2 插件能力。

### 6.3 从配置意图到验证请求

1. **按路径转发**：创建 Pool，再让入口路径规则引用一个指向该池的路由。客户端只发送 URL 和原请求；不需要 `model`，也不要求 APISIX 注入 ID。
2. **同名模型分流**：在 `by_model` 入口创建 `qwen`，引用分别配置了真实上游模型名的两个 Pool，设置 `70/30` 权重。单候选采用默认选择器，权重分流由控制面编译成内置选择器，无需手工组装插件链。
3. **引擎感知调度**：进入目标 Pool，按需选择队列感知、前缀缓存或 PD Profile；生产方只在需要定制时展开显式插件配置。简洁配置与显式配置编译为统一执行计划，同一阶段的冲突声明应拒绝。
4. **预览、发布、验证**：先查看执行计划与差异，再确认目标副本的 `appliedRevision`。OpenAI 兼容入口的 `GET /v1/models` 从生效快照列出调用方有权访问的对外模型别名，不透传上游列表，不列 `by_path` 内部路由键。随后用标准客户端发请求；需要排查时通过 Admin `Explain` 看模拟决策，或按请求 ID 查看真实 L1/L2 和尝试轨迹。

---

## 7. 运维与典型使用流程

### 7.1 部署形态

- **单机快速体验（单二进制合并 Control + Data Plane）**：
  ```bash
  inferbraid serve --store sqlite:///var/lib/inferbraid/data.db --listen :8080 --admin-listen :9090
  ```
- **大规模云原生生产（Control Plane 与 Data Plane 分离 + 独立 Operator + 可选 Dashboard）**：
  - Control Plane（2~3 副本）默认连接关系型 DB（PostgreSQL / MySQL）Store，承载事务发布、历史 revision、发布与摘流状态、凭证版本和索引查询；动态端点保存在按 Pool UID 和发现绑定分区的独立状态层，控制面间广播只触发对账，避免高频 Pod 变化污染配置发布表；对外提供带鉴权的 Admin API 与同步流；
  - Data Plane（N 副本）零 DB 依赖，按所属 `releaseGroup` 从 Control Plane 订阅增量快照并通过内部通道领取授权的凭证版本，不保存配置权威状态，可水平扩缩容；
  - `inferbraid-operator` 部署在 K8s 集群中同步 CRD/Pod/Secret 并回写 Status；
  - `InferBraid Dashboard` 只指向 Admin API，展示 `API` / `CRD` 来源，不调用 Kubernetes API。

**计划内滚动升级与优雅退出**：先预热能执行现网计划且已能接流量的替代副本，再通过持久化摘流操作交接。入口控制方确认分配屏障和已发送请求交接，CP 才向旧 DP 发 `Drain`；DP 停收并报告 `Draining` 后退出发布门禁，完成已受理请求（含排队和长流）并报告 `InstanceDrained` 后才停止。确认缺失时暂停替换。先滚动宿主再启用新能力，回滚先收敛到新旧兼容的计划。`SIGTERM` 是有界排空兜底，强制取消不能计为无损。详见[滚动升级与无损排空契约](inferbraid-upgrade-contract.md)。

**依赖故障边界**：控制面、Store 或 Operator 暂停时，已就绪的数据面可按最后可用配置处理请求，但仍遵循端点发现、撤销及调度信号各自的有效期；新数据面未通过入流门禁不接流量。Dashboard/CLI 停止不影响推理。制品仓库故障阻止尚未预热的新版本发布，不撤下已运行版本；同步外置插件故障按挂载点失败策略处理，异步观测故障只影响事件交付。

### 7.2 热插件零重启发布与回滚

1. **上传注册新版本**：通过 Dashboard / Admin API（`PUT /admin/v1/namespaces/{ns}/plugins/custom-kv-scorer/versions/v1.3.0`）或 `kubectl apply` 注册 `custom-kv-scorer@v1.3.0`；注册不改变任何挂载。
2. **可选 Shadow 验证**：发布保留 `active: ...@v1.2.0`、新增 `shadow: ...@v1.3.0` 的候选。预热并生效后，观察真实流量的影子决策差异与延迟。
3. **发布新版**：提交将 `active` 改为 `v1.3.0`、移除 `shadow` 的候选，通过 `GET /admin/v1/releases/{id}` 查看目标发布组的预热和提交结果。Shadow 验证通过不能代替新版候选的发布门禁。
4. **确认激活与排空**：按副本核对 `appliedRevision`。各副本激活后，新请求使用新版，在途流式请求继续引用旧版直至排空，紧急撤销除外。
5. **回滚**：把 `active` 恢复为未撤销且仍可用的 `v1.2.0`，作为新 revision 按相同流程发布；副本可复用仍可用的旧版本制品。

### 7.3 单请求决策排障

```bash
curl -H "Authorization: Bearer $INFERBRAID_ADMIN_TOKEN" \
  -H 'Content-Type: application/json' \
  https://inferbraid-admin.example.com/admin/v1/diagnostics/explain \
  -d '{"namespace":"default","entry":"entry-12","path":"/v1/chat/completions","model":"qwen"}'
```

`Explain` 需要独立诊断权限并按作用域审计、限流。默认是无副作用模拟：不发推理、不扣额度，无法模拟的阶段标记为未评估。输出当前生效 revision、候选淘汰原因、得分及预测选点，默认脱敏；真实回退轨迹通过受授权的请求追踪查询。数据面不因普通客户端传入诊断 Header 暴露内部决策。

---

## 8. 外部平台集成模式

以下是目标架构的两条接入路径。外部平台根据资源管理方式选择路径，切换流量时以 `Entry` 为单位验证：

- **路径 A（直连 Admin API）**：外部平台的同步器提交 `Credential`、`BackendPool`、`Entry` 和 `ModelRoute`；动态端点发现接线完成后，可通过独立的发现契约提交端点状态。
- **路径 B（Kubernetes CRD + 独立 Operator）**：平台写入 CRD 与 Secret，由 `inferbraid-operator` 通过 Admin API 协调并回写状态。

平台特有的策略通过插件或下游系统接入：
- **`Auth` 插件**：外置插件调用身份认证服务，校验调用方凭证并返回 `subject`、受信 `attrs` 和可选的 `allowed_models`。
- **`Observer` 插件**：异步消费上游报告的 Token `Usage`、完整性状态、请求与尝试 ID、模型及选路信息，转换为外部用量或日志格式。计费由插件或下游系统负责。
- **存量灰度切换**：在上层入口逐个 `Entry` 切流，验证鉴权、路由和观测职责的交接，保留独立回退路径。

---

## 9. 性能架构与验收

### 9.1 请求热路径

- **默认路径进程内完成**：每个请求读取一次配置 revision；路由索引、插件执行计划和池的候选索引在发布时构建。默认不访问控制面、K8s API 或数据库，不等待指标采集。共享配额等确需外部状态的策略可以调用外置插件，但这部分开销计入该路由的请求预算。
- **L1 按模型名索引，L2 限制工作量**：L1 先按入口和请求模型定位路由，仅在该路由关联的 Pool 中执行策略。L2 基于本地端点与指标快照选点，默认策略使用有界候选集；依赖前缀命中的策略可先按索引召回候选。插件可声明需要更宽的候选范围，但必须配置上限，不能隐式扫描整个集群。队列或 KV 信号过期时，降级到仍可验证的健康、负载等信号；陈旧指标不等于端点健康。
- **扩展统一契约，按载体分配预算**：轻量规则可用 CEL，高频计算优先走 Go 或经压测的 WASM；外置 gRPC/UDS 插件复用连接，L2 一次批量提交候选，不对每个端点发 RPC。每个同步扩展点设超时、输入大小、并发与排队上限，所有选路、准入和回退共用请求剩余预算。鉴权与强制准入失败时拒绝请求；可选打分失败时，只能按已配置策略降级至合法候选。
- **SSE 不整流缓冲**：请求模型与用量解析、正文改写均受字节上限约束；仅需用量时增量解析，避免整段响应反复序列化或复制。下游慢读通过有界缓冲和写超时施加背压，断连及时取消上游。上游连接池按目标及传输安全配置复用，与外置插件的连接池及并发配额隔离。
- **后台负载不挤占请求**：插件编译、快照构建、Shadow 和普通观测均有独立资源预算；Shadow 过载主动跳过。热切换压测必须包含长流持有旧版本造成的内存峰值。Token 用量随响应增量解析，尝试收尾时通过有界通道异步导出；观测通道积压不阻塞推理或触发准入拒绝，丢弃要有计数。

### 9.2 性能验收口径

- **分别测量各段延迟再定 SLO**：用固定响应与流式节奏的模拟后端，在相同硬件、连接复用、TLS、请求体大小和并发下比较直连、纯代理、默认 L1/L2、挂 WASM、挂外置插件。分别记录网关接收到上游发起的耗时、上游首个有效内容到下游写出的耗时，以及客户端端到端 TTFT；真实推理后端另测，避免把模型预填充耗时算进网关。区分首字节与首个有效 Token。
- **容量与尾延迟一起验收**：记录 P50/P95/P99、成功吞吐、活跃流数、CPU、RSS、连接与队列水位、插件超时率。覆盖长短流混跑、大请求体、大池、高端点变更率和插件慢响应；用开放式负载逐级加压，报告达到声明 SLO 的最大稳定吞吐，以及过载时是否有界排队、可控拒绝并能恢复。
- **发布不靠平均值过关**：同时压测热更新、控制面断连、端点抖动、客户端慢读和观测通道积压，分入口和插件观测 P99 与失败率。发布基准须标注硬件、工作负载、路由/池规模及插件配置；未实测前不把运行时类型等同于固定延迟承诺。

### 9.3 其他目标架构验收

- **可插拔**：第三方不改核心源码，通过公开契约接入 L1 选服务和 L2 批量选副本插件；能按作用域挂载、灰度、激活和回滚，两层独立演进。ABI 和 RPC 协议支持版本协商，不兼容扩展在预检阶段拒绝。
- **稳定**：负载下验证插件超时、崩溃、非法选择、加载失败、多副本错峰激活以及 SSE 断连；在途流不因配置换版被主动切断，失败范围受配置作用域约束。对比默认和扩展路径的 P99 网关开销及首 Token 延迟。
- **云原生**：验证 API/CRD 来源可辨认；删除网关侧 CRD 来源记录不删除 Kubernetes 对象，并在重新协调后恢复。验证 Operator 重启、控制面断连、端点缩容、多副本滚动发布后，资源和生效状态重新收敛。
- **生态兼容边界**：Gateway API / InferencePool 的资源翻译和 EPP 委托独立声明及验收。PD 交接属于执行器，供应商协议转换属于协议适配器，KV 事件属于信号生产者，不要求业务工作负载由网关管理。
- **多副本发布与故障验收**：覆盖并发基线冲突、依赖未齐、部分预热 NACK、优雅摘流与异常失联的区别、未知成员确认退服、提交前后控制面切换及部分副本未应用。接管重用持久化计划，旧会话 ACK 不推进提交；新旧发现绑定并存，旧观测晚到也不能续期。验证目标规模下的同步与续期、抗惊群选点和容量保护。
- **请求、改写与发现验收**：同池重选只换端点预留，跨池回退重新准入，取消或失败不泄漏资源；上游发送状态不明、超过 `maxReplayBufferBytes` 或仅下游响应头已提交时，默认都不重试。验证四段推理超时、Stage 3a 改写后硬约束复核、流式响应窗口拦截、路径拼接改写及 SSRF 目标阻断；验证 Data Plane `SIGTERM` 优雅退出与超时租约释放。覆盖旧代际更新、单调时钟陈旧判定、仅 Operator 失联、仅数据面断连和端点摘流时的连接复用；陈旧池按策略拒绝新尝试或显式降级，已有流不因正常摘流被主动取消。
- **凭证与 Token 用量验收**：验证副本跨发布组领取被拒绝、快照不含密钥、轮换期间旧流和重试固定版本、断连副本遵循单调时钟撤销期限、回滚不能复用已撤销版本、WASM 制品源白名单与签名校验。覆盖累计与增量、真实零值、部分/缺失、非 Token 接口及多次尝试的用量归因；观测插件不可用时验证丢弃计数，推理行为不受影响。
- **计划内升级验收**：长短流、队列及连接复用混跑时，分别滚动升级网关进程与插件服务，验证已受理请求不丢失、已提交流不中断、上游不重复执行；验证混部兼容、旧版本排空、状态迁移与回滚。超时强制取消必须单独计数，不视为无损。无损条件和测试场景见[升级契约](inferbraid-upgrade-contract.md)。

---

## 10. 对外契约边界

以下是目标架构必须长期维护的契约，不划分实施批次：

1. [推理协议与能力匹配契约](inferbraid-inference-protocol.md)：入口与上游编解码、`RequestMeta`、能力匹配、流式提交、状态绑定与真实 `Usage`。
2. [插件 SPI、ABI 与兼容性契约](inferbraid-plugin-contract.md)：九类插件的阶段语义、权限和失败策略，Go SPI、gRPC/UDS、WASM Host ABI 及 CEL 的独立版本边界，并区分 Gateway API 翻译和 EPP 委托。
3. [控制面与数据面同步契约](inferbraid-control-data-sync.md)：发布组、能力协商、配置快照、动态发现、撤销及故障恢复。
4. [滚动升级与无损排空契约](inferbraid-upgrade-contract.md)：插件换版、服务重启、混部兼容、入口摘流、状态演进和回滚。

Admin OpenAPI、CRD Schema、执行计划 Schema、Protobuf 与插件 SDK 依据上述契约分别定义；各契约列出的场景进入一致性套件。Operator 另覆盖来源、记录删除重建、旧 UID 隔离和状态回写；发布新契约前运行旧版 SDK/制品兼容测试。

开工入口见[开发指南](inferbraid-development-guide.md)。具体组件交接查[组件开发手册](inferbraid-component-development.md)，插件阶段与实现载体查[插件开发手册](inferbraid-plugin-development.md)。

## 11. 开源参考

- [LiteLLM model groups](https://docs.litellm.ai/docs/router/learn/deployments_and_model_groups)：参考对外别名与部署身份分离，不照搬其重试默认值。
- [Kthena Router](https://kthena.volcano.sh/docs/user-guide/router-routing)：参考路由、服务与 Pod selector 建模；K8s 发现留在 Operator。
- [SMG 多 Worker](https://smg-project.github.io/smg/getting-started/multiple-workers/)与[调度配置](https://smg-project.github.io/smg/reference/configuration/)：参考动态注册、缓存与负载平衡、Prefill/Decode 分开选点；SMG 同时覆盖部分 L1 用例。
- [llm-d Request Scheduler](https://llm-d.ai/docs/architecture/router/scheduling)与[Gateway API Inference Extension](https://gateway-api-inference-extension.sigs.k8s.io/concepts/api-overview/)：参考调度 Profile、信号与打分分离，以及 `InferencePool` 和 EPP 的集成边界。
- [Envoy xDS](https://www.envoyproxy.io/docs/envoy/latest/api-docs/xds_protocol)：参考 ACK/NACK、预热和生效分离，不承诺协议兼容。
