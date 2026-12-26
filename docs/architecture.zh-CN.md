# InferBraid 架构

[English](architecture.md) | 简体中文

InferBraid 把**配置发布**和**推理流量**分开处理，把路由分成两步：L1 选服务池，L2 在自托管池内选副本。客户端请求一个稳定的模型名称，不需要知道后端部署、地址和凭证。

![InferBraid 架构：控制面发布执行计划，数据面鉴权并执行 L1/L2 路由](../assets/architecture.svg)

## 各组件的定位

| 组件 | 职责及边界 | 代码与接口 |
| --- | --- | --- |
| Dashboard、CLI、Admin REST | 保存草稿、预览并发布、查看生效状态，不承接推理流量 | [Dashboard](../dashboard/)、[CLI](../internal/cli/)、[Admin OpenAPI](../api/admin/v1/openapi.yaml) |
| 控制面（CP） | 管理声明和版本、编译计划、协调预热与生效、分发配置和运行时更新 | [Admin](../internal/control/admin/)、[编译器](../internal/control/compiler/)、[发布协调器](../internal/control/release/) |
| 配置库（Store） | 保存声明、发布记录与撤销状态；事务归控制面使用，数据面不直连 | [Store SPI](../sdk/go/store/)、[实现](../internal/control/store/) |
| 控制同步 | 分发版本化计划和运行时更新，回报预热、应用与会话入流状态；不向应用提供推理接口 | [同步契约](../api/sync/v1/)、[CP Hub](../internal/control/sync/)、[DP 客户端](../internal/dataplane/sync/) |
| 数据面（DP） | 入口匹配、鉴权、调度、转发和处理流式响应；请求不查控制面、Store 或 Kubernetes | [HTTP 服务](../internal/dataplane/httpserver/)、[请求管道](../internal/dataplane/pipeline/) |
| 协议适配器 | 解码报文为路由所需元数据，处理协议专有的编码；L1/L2 不解析厂商报文 | [内置协议](../internal/plugins/builtin/protocol/) |
| 插件运行时与阶段编排 | 预热计划固定的实现版本，校验挂载配置，按阶段传入数据、复核结果 | [运行时](../internal/plugins/runtime/)、[Go SPI](../sdk/go/plugin/)、[插件开发](plugins.zh-CN.md) |
| 上游执行与传输 | 复核目标、注入上游凭证、管理超时和背压、记录请求是否可能已发出 | [代理](../internal/dataplane/proxy/)、[传输](../internal/dataplane/transport/) |
| 运行时视图与信号 | 在数据面本地维护端点、健康和调度输入；信号在推理链路之外采集，不能用来增加获准目标 | [端点视图](../internal/dataplane/discovery/)、[信号存储与调度器](../internal/dataplane/signals/) |
| 观测 | 异步接收限量、脱敏的事件，不参与路由或持久计费 | [Observer](../internal/plugins/builtin/observer/) |
| Kubernetes Operator | 通过 Admin 同步支持的 Kubernetes 资源，与 Core 分模块维护 | [Operator](../operator/) |

默认的 `merged` 模式在一个进程内运行两个逻辑角色，适合单机 SQLite 部署。拆分时 `cp` 和 `dp` 通过 mTLS 同步，配置库只归控制面使用。启动方式和参数见[快速部署](quickstart.zh-CN.md)。

## 资源模型

| 对象 | 决定什么 |
| --- | --- |
| `Entry` | 哪个 Host 和路径接收请求，用哪个协议和调用方认证方式 |
| `ModelRoute` | 客户端模型名映射到哪些服务池，怎么分配流量 |
| `BackendPool` | 上游模型名、端点、上游凭证引用，以及自托管池内如何选副本 |
| `PluginVersion` | 路由挂载引用的实现版本，格式为 `name@version`；声明本身不安装插件，不赋予 socket 访问权限 |
| `CallerKey` | 调用方访问网关的 API Key，可限定入口和模型；变更独立同步 |
| `Credential` | 网关访问上游的凭证；计划引用具体版本 |

`namespace` 用于资源归属和授权，`releaseGroup` 指定计划发布到哪组网关实例。快速部署使用 `default` 命名空间和发布组。

## 配置发布路径

1. **保存草稿**：通过 Dashboard 或 Admin API 写入声明。使用 API 返回的 revision 防止并发编辑互相覆盖；保存并不改变流量。
2. **预览**：对 `POST /admin/v1/releases/preview` 提交固定的 requestId、发布组、基线和选中的版本。控制面编译计划并解析依赖；预览不会生效。
3. **发布和预热**：保持预览输入不变，附上 previewRef 提交 `POST /admin/v1/releases`。响应丢失时用 releaseGroup 和 requestId 通过 `GET /admin/v1/release-requests` 查询。相关的在服数据面校验实现并预热候选，拒绝预热会阻止本次发布，已经生效的计划不被替换。
4. **提交、应用和入流**：控制面在门禁通过后提交，数据面应用并获准入流。用 `GET /admin/v1/releases/{id}`、`GET /admin/v1/status` 查看状态，用推理监听的 `/readyz` 检查本实例是否接流量。

计划切换影响新请求。在途请求保留原计划和插件实例引用，仍受撤销规则约束。回滚通过新发布完成，不能恢复已撤销的版本。

数据面建立控制会话时声明支持的计划格式及运行能力。控制面在下发候选计划前和提交前，都逐个校验门禁中已入流成员是否满足计划格式和必需能力。数据面在使用前独立校验计划身份、摘要及兼容性。`plan/v1` 的规范化编码已冻结，见[计划契约与混合版本升级顺序](../api/plan/v1/README.md)。

撤销针对发布组内固定的 `namespace/name@version`。控制面拒绝依赖已撤销版本的候选；数据面在新使用前检查本地撤销视图。收到并应用硬撤销后，数据面还会取消已登记的本地工作。CallerKey 和发现也使用有有效期的本地视图，过期可阻止新请求，但推理不会逐请求访问 CP。

## 推理请求路径

1. 客户端向 `POST /v1/chat/completions` 发送匹配入口的 Host、模型名和调用方 API Key。网关匹配入口、解码，验证身份和模型权限后才进入调度。
2. **L1** 从获准的服务池中选择，内置策略可按权重分流。插件只在宿主给出的候选集合内表达偏好或过滤。
3. **L2** 仅在 `self_hosted` 池内运行，通过过滤或评分选副本。`external` 池跳过 L2，必须且只能配置一个静态 HTTPS 端点。跨供应商回退通过多个池和 L1 配置。
4. 网关校验目标、注入单独配置的上游凭证；调用方密钥不会转发。如果请求可能已经发出，或响应已经提交给客户端，网关不会重放。
5. 适配器返回 JSON 或转送 SSE。用量反映上游报告的 Token 数，保留缺失或部分报告的状态；调度估算不算用量，Core 不计费。

## 插件架构

**全插件化是架构目标。** 协议、认证、路由、变换、信号、观测、上游执行和存储有各自的契约和生命周期。授权、目标校验、凭证交付、受控传输和计划生效仍由宿主负责。内置实现随 Core 交付；已开放的第三方路由插件走[公开 Protobuf](../api/plugin/v1/plugin.proto)和本地 Unix socket，只接收当前阶段所需的输入。

## 开发者从哪里接入

- **接入应用**：参考[快速部署](quickstart.zh-CN.md)，向 `/v1/chat/completions` 发请求。管理和推理使用不同监听与凭证。
- **配置自动化**：按 [Admin OpenAPI](../api/admin/v1/openapi.yaml) 组装请求。[单机示例](../examples/standalone/)演示草稿写入、选版本、发布和状态检查。
- **接入决策插件**：从[插件指南](plugins.zh-CN.md)与 [L2 评分插件](../examples/plugins/l2-score-grpc/)开始，发布后用真实网关请求确认哪个上游处理了请求。
- **修改 Core**：从组件表中的责任包入手，公开接口放在 [`api/`](../api/) 或 [`sdk/go/`](../sdk/go/)。运行 `make check` 检查 Core、Operator 及契约；修改网关行为还要运行 `make test-e2e`。工具链和检查要求见 [CONTRIBUTING](../CONTRIBUTING.md)。

## 当前开放范围

- **可部署和验证**：单机 SQLite、静态上游、OpenAI Chat JSON/SSE、API Key 认证、内置路由以及嵌入式 Dashboard。本仓库的公开示例使用本地 Mock 模型；不据此承诺特定引擎兼容性或生产 SLO。
- **可扩展**：第三方插件可通过公开 Protobuf 和本地 Unix socket 接入 L1 `Match` / `Filter` 和 L2 `Filter` / `Score` / `Pick`。见[插件开发指南](plugins.zh-CN.md)。
- **预览**：Kubernetes Operator 是预览模块。Core 的 tag 发布不包含 Operator 产物，真实集群检查是可选门禁，不是发布门禁。见 [Operator 模块](../operator/)。
- **当前不开放**：其他外置阶段及 TCP、WASM、CEL 不属于这条正式发布路径。Gateway API 及 EPP（Endpoint Picker Extension）不在当前 Core 发布范围内。
- 全量能力状态及生产验收范围见[功能与路线图](features.zh-CN.md)。
