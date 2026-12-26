# 开发第三方路由插件

[English](plugins.md) | 简体中文

第三方可以实现公开的 gRPC 服务，通过本地 Unix socket 接入 InferBraid，无需修改或重编网关。当前公开入口用于选池和选副本；是否可发布，以部署实例的 `GET /admin/v1/plugins` 和发布预览为准。

| 阶段 | 挂载位置 | 插件可以做什么 |
| --- | --- | --- |
| `L1.Match` | `ModelRoute.l1Pipeline.match` | 在现有服务池中表达偏好 |
| `L1.Filter` | `ModelRoute.l1Pipeline.filter` | 返回允许继续参与选池的候选 ID |
| `L1.Select` | `ModelRoute.l1Pipeline.select` | 仅可选择一个已授权池，只投影无符号 32 位 cost_units、latency_ms、capacity 提示，缺失则省略。空 ID 或未知 ID 均拒绝请求。 |
| `L2.Filter` | `BackendPool.l2Pipeline.filter` | 在 `self_hosted` 池内筛选候选副本 |
| `L2.Score` | `BackendPool.l2Pipeline.score` | 给候选副本返回 `[0, 1]` 的有限数值评分，由宿主合成并通过 `aggregated_scores` 传给 `L2.Pick` |
| `L2.Pick` | `BackendPool.l2Pipeline.pick` | 选定一个已授权副本 ID，并可返回已注册的执行计划（`plan_type`、`plan_version`、`execution_plan`） |

外置 RequestAdmit 和 ConsumeEvents 已接入。外置认证、变换以及 TCP、WASM、CEL 暂未开放。`L2.Pick` 始终采用 fail-closed 策略（不支持 `failurePolicy: skip`），其 `execution_plan` 载荷有字节上限，并会由宿主按当前池的授权端点和代际复核；非默认执行计划（例如后续接入的 PD 分离引擎协议）需在宿主注册对应的 `PlanExecutor`，未配置时将 fail-closed 拒绝而不发送上游流量。[Go SPI 阶段目录](../sdk/go/plugin/stages.go)定义阶段可用于哪些类别和载体，不等同于 Core 已接入该实现。Protobuf 文件里存在某个 RPC，不表示 Core 可以发布它；`Explain` 和 Shadow 不调用本指南中的外置服务。

## 1. 运行第一个插件

在 Linux 上安装 `go.mod` 指定的 Go、Bash、Python 3 和 curl，从仓库根目录执行：

```bash
bash ./examples/plugins/l2-score-grpc/run.sh
```

示例会启动网关、插件和两个 Mock 模型，用 Admin API 写草稿、预览并发布，然后发送真实 HTTP 推理请求。成功时输出 `Selected endpoint: preferred`，并清理临时进程和文件。服务注册和计算逻辑见[评分器源码](../examples/plugins/l2-score-grpc/main.go)，完整流程见[示例目录](../examples/plugins/l2-score-grpc/)。

如需运行端到端的 `L2.Score` -> `L2.Pick` 串联示例（演示 `L2.Pick` 消费宿主聚合的 `aggregated_scores`，以及输出 `prefill-decode/v1` 执行计划的模板），可执行：

```bash
bash ./examples/plugins/l2-pick-grpc/run.sh
```

单端点和 `prefill-decode/v1` 两种挂载配置见[选点器源码](../examples/plugins/l2-pick-grpc/main.go)与[示例说明](../examples/plugins/l2-pick-grpc/README.md)。

## 2. 实现服务

使用 [`plugin.proto`](../api/plugin/v1/plugin.proto) 生成所用语言的绑定，或在 Go 中直接导入 `github.com/inferbraid/inferbraid/api/plugin/v1`。

实现 `PluginInfo.Describe` 和 `PluginInfo.ValidateConfig`，再实现 `L1` 或 `L2` 服务中声明的 RPC。以 `demo-score@v1` 的 `L2.Score` 为例：

1. `Describe` 返回 `name=demo-score`、`version=v1`、`category=l2`、`runtime=grpc`、`stages=["Score"]`、`implementation_id=example/l2-score-grpc/1` 和 `contract_version=inferbraid.plugin.v1`。当前路径不开放额外宿主能力或权限。插件清单只是声明，宿主在创建实例前按具体挂载校验授权。
2. `ValidateConfig` 校验挂载的 JSON；示例要求 `{"preferredId":"preferred"}`。从每次请求的 `config` 读取当前挂载配置，不要在 `ValidateConfig` 里把它存成服务全局状态：同一版本可在多个池上以不同配置运行。
3. `Score` 根据 `candidates` 返回 `candidate_id` 与 `score`。只返回传入的 ID，不重复打分。未评分与评分为零含义不同；必需评分阶段不能用空结果表示成功。按 RPC 的 deadline 和取消信号停止工作。

网关传入决策需要的元数据、候选、配置和调用上下文，不发送请求正文、调用方令牌、上游凭证或调用方身份。不要把秘密填进挂载配置。返回值仍须经网关校验，插件不能新增目标或替网关发送推理请求。

v1 在线传输的 `RequestMeta` 只包含操作、路由键、响应模式、所需能力、输入 Token 估值与显式预算。Go 适配器里的 `RequestMeta.Extensions` 仅限本地使用，不能用来增加线协议字段或写入可信调用方属性。缓存与会话路由信号仍在规划中。此类信号须有类型化、可版本化的契约和明确的阶段与挂载权限，由宿主按命名空间过滤并限制大小。插件若必需的信号不受支持，须在准备阶段拒绝，不能透传原始扩展字段或静默降级策略。

### JSON 配置兼容性

写入 Entry、ModelRoute 和 BackendPool 时，同一 JSON 对象内的字段名必须唯一，
包括数组中的对象。JSON 转义解码后，映射到同一宿主结构体字段的别名（如 `config` 和 `Config`）视为重复。
插件自定义 JSON 和 map 键仍区分大小写，不同对象可以使用同名字段。
歧义声明在保存草稿前返回 HTTP 400。若历史版本在预览或发布时未通过此检查，
请修正声明并提交新版本。CLI 也会在解析输入文件前检查这三类声明。

计划配置精确保留整数字面量，小数和指数形式沿用 v1 规范化规则。
旧版读取方可能舍入大整数并算出不同的摘要。发布含有超出 float64 精确范围的整数配置前，
请先升级所有参与读取计划的组件。旧计划中已被舍入的值无法从该计划恢复。

## 3. 安装并发布

### 部署审批与迁移

只传目录文件将启动失败。旧的未签名目录仅供隔离开发，所有角色须显式加 `--development-plugins`，与 `--production` 和 `--plugin-trust-file` 互斥。Core 不预置信任根。

1. 发布者对 Go `json.Marshal` 序列化 [ReleaseManifest](../internal/plugins/runtime/grpc/installation.go) 的原始字节做 Ed25519 签名。使用 `linux/<GOARCH>`、`inferbraid.plugin.v1`、目录中的阶段顺序、空 `Dependencies` 数组及未来的 RFC3339 时间 `SupportedUntil`。对可执行文件原始字节及目录中 configSchema 原始 JSON 分别计算摘要，缺省 schema 按零字节算。摘要统一用无前缀的小写 SHA-256 十六进制。
2. 部署安全负责人独立认证发布者公钥，批准具体清单摘要、版本和配置。在 CP 和每台 DP 下发 root 管理、至多 1 MiB、以 `name@version` 为键的 JSON 对象。每条 `Installation` 包含 `Publisher`、部署方固定的 32 字节原始公钥 `PublicKey`、`ApprovedDigest`、原始 `Manifest`、`Signature`、本机 `Socket`、数字 `PeerUID` 和 `Approvals`（逐项列出 `Namespace`、`ReleaseGroup`、`Resource`、`MountID`、`Stage`、`ConfigSHA256` 的完整组合，对编译后挂载配置计算摘要，Score 须去掉聚合选项）。三个二进制字段用标准 base64。禁止从插件或目录导入审批值。保留每台 DP 的安装记录和核验文件清单。见[临时拆分签名夹具](../tests/integration/signed_plugin_linux_test.go)。
3. 将下方目录示例改为 `"peerUid": 19042`（每版本独占非零 UID）和 `"socket": "/run/inferbraid/demo-score@v1/rpc"`。将无外部依赖的静态 ELF 命名为 `plugin`，与 socket 同目录。各角色使用同架构 Linux。可信进程管理器须在 Prepare 前锁定版本目录。证明文件、程序和所有祖先目录由 root 持有，禁止符号链接、组或其他用户写入。禁止可写别名、传递监听描述符、加载额外代码及原地替换。仅网关可连接 socket。DP 需能读取 Linux 对端凭据，并在同一 PID 命名空间查询 `/proc/<pid>/exe`，缺权限则拒绝。部署侧限制 CPU、内存、PID、文件、出网及密钥访问。
4. 升级前先发布不含旧未签名挂载的过渡版本，确认准入后排空旧安装，所有角色同步升级并使用 `--plugin-catalog-file /etc/inferbraid/plugins.json --plugin-trust-file /etc/inferbraid/approved.json`。声明中的实现 ID 保持原值，重新发布 revision。计划在原有实现 ID 字段保留 `signed-sha256:<清单摘要>`。旧的未签名计划不能在受信模式激活。更改证明须重启进程并重新 Prepare。过期阻止新 Prepare，已激活工作须走撤销流程。

升级前须替换缺少作用域的旧 `Configs` 记录。例如 `{"Namespace":"default","ReleaseGroup":"local","Resource":"pool/pool-a","MountID":"pool-a-score","Stage":"Score","ConfigSHA256":"<批准摘要>"}` 只授权这一组合。编译和 Prepare 都逐项核验，缺失作用域不授权。合并模式冷启动时，若已提交计划无法通过 Prepare，Admin 仍可用，数据面就绪检查和推理返回 503。Resource 填编译后阶段的 scope。旧准入为 Unknown 时，用 `GET /admin/v1/release-groups/{group}/status` 查原准入代次。仅在独立确认旧进程已终止后，为该准入代次创建撤离操作，通过 `PUT /admin/v1/withdrawals/{id}/termination-confirmation` 提交终止证据。重启本身不能证明隔离或排空。通过 Admin 以已提交 revision 为基线发布修正版本，等待准入。回退目录前，重新以新 revision 发布过渡配置，确认准入并排空。请勿启用未签名模式恢复。

Prepare 核验审批、对端、程序 inode 和摘要、Describe、ValidateConfig。推理时不读盘验签。固定连接禁用客户端空闲回收。断连永久隔离该实例。同 UID 重启也须恢复获批进程并重新准备新 revision。旧请求和租约固定原实例。清理告警需排查并由插件核销遗留租约。RPC 收发各限 4 MiB，单实例并发 32、调用上限 2 秒、预热 5 秒，宿主更短限制仍生效。取消后远端可能继续执行。

决策 RPC 携带挂载配置。RequestAdmit 和 Observer 每版本在进程生命周期内各限一份获批配置。固定准入命名空间和事件输出目标。ValidateConfig 禁止修改全局状态。变更策略或输出目标须使用单独版本和进程。

使用本机已批准的同架构镜像运行 [Linux 验证](../scripts/test-signed-plugins.sh)。仅在无外网的一次性测试容器内授予 SYS_PTRACE，以便核对对端。

```sh
PLUGIN_TEST_IMAGE="$LOCAL_TEST_IMAGE" scripts/test-signed-plugins.sh
```

### 隔离开发示例

部署方启动插件，使其监听版本专用的绝对 socket 路径，再写入受控目录文件，例如 `plugins.json`：

```json
[
  {
    "name": "demo-score",
    "version": "v1",
    "implementationId": "example/l2-score-grpc/1",
    "category": "l2",
    "stages": ["Score"],
    "configSchema": {
      "type": "object",
      "additionalProperties": false,
      "properties": {"preferredId": {"type": "string", "enum": ["preferred"]}}
    },
    "sensitivePolicy": "deny",
    "configScopes": [
      {"namespace": "default", "releaseGroup": "plugin-demo", "resource": "pool/mock-pool", "mountId": "mock-pool-score", "stage": "Score"}
    ],
    "socket": "/run/inferbraid/plugins/demo-score/v1/score.sock"
  }
]
```

启动 Core 时传入 `--development-plugins --plugin-catalog-file /path/to/plugins.json`。拆分部署时，控制面和目标发布组中的每个数据面都要配置目录；每个数据面要能访问对应 socket。容器运行时，把目录文件和 socket 所在目录挂入容器，目录中写容器内的绝对 socket 路径。限制谁能写目录和替换 socket，只给网关进程连接权限。

本例假设发布组为 `plugin-demo`、命名空间为 `default`，自托管池 `mock-pool` 的第一个评分器使用默认挂载 ID，目标端点 ID 为 `preferred`。替换这些值时要同步修改宿主授权范围。详情见[外置配置校验](admin-evidence.zh-CN.md)。

在 Dashboard 的**插件中心**选择外部版本 `demo-score@v1`，核对命名空间、发布组、实现 ID 和阶段。若已有声明，先加载并检查影响范围。首次注册时，有读写权限的用户可以确认创建仅含目录元数据的草稿。此操作不会上传程序、编辑配置或发布流量。通用配置只读时，需要由有权限的管理员核对宿主策略并通过 Admin API 提交下方的池配置。发布后请核对目标组的实际应用情况与请求记录。

也可以通过 [Admin REST API](../api/admin/v1/openapi.yaml) 的 `PUT /admin/v1/namespaces/{ns}/plugins/demo-score/versions/v1` 创建 `PluginVersion` 草稿：

```json
{
  "category": "l2",
  "carrier": "grpc",
  "implementationId": "example/l2-score-grpc/1",
  "stages": ["Score"]
}
```

Admin 声明不能提供或覆盖 socket 地址。在 `self_hosted` 池中加入以下配置片段，保留原来的端点、上游模型、协议和其他阶段：

```json
{
  "l2Pipeline": {
    "score": [
      {"active": "demo-score@v1", "config": {"preferredId": "preferred"}}
    ]
  }
}
```

预览并发布，选择插件版本、入口、路由、池和用到的凭证版本。数据面预热时连接插件，核对 `Describe` 并运行 `ValidateConfig`；版本、阶段或实现不匹配时，候选不通过预热。等计划应用及数据面入流后，再发送请求验证选点结果。

修改实现时发布新的 `name@version`，不要就地替换已有版本。旧计划或在途请求仍引用旧版本时，保留其服务和 socket。调试时先用 `GET /admin/v1/plugins` 查能力，再用发布预览、版本状态和插件日志区分“未安装”“未挂载”和“预热失败”。

## 5. 运行 Linux 治理演示

在仓库根目录执行以下命令。测试启动合并模式网关、两个模拟 OpenAI 上游、v1 和 v2 两个独立准入子进程，以及测试进程内通过 gRPC 提供服务的观察器。

```sh
go test -v -count=1 ./tests/e2e/full -run '^TestExternalGovernanceThroughGateway$'
```

测试将两个 socket 写入目录并发布 v1。容量拒绝返回 429。四条 JSON 响应分别验证累计输入、输出和总 Token 数（8/16/24）、缺失用量（无 semantics）、部分用量（4/缺失/缺失）和显式全零。本次受控测试要求每条成功请求在三秒内收到请求 ID 一致、用量匹配的 usage 事件和完成事件。观察器仍按尽力而为方式投递。

保留三次发布的 revision 日志。池 A 的 SSE 租约 `v1-6` 保持期间，v2 首次连接被拒后安全重试，由池 B 处理请求（1/2/3）。两次尝试共用一次准入、释放及完成结算。检查升级后 v1 继续续租，流结束时仅释放一次。测试以新 revision 重新发布原选择，验证 `v1-7` 后停止 v1，预期返回 503。两次拒绝均不增加上游调用。预期池 A 调用六次、池 B 一次，成功完成事件共七条。该演示未验证 Redis、真实引擎、拆分部署或生产就绪性。


响应提交后若传输失败，网关保留实际 HTTP 状态码。取消、超时、传输中断或上游 HTTP 错误均产生 `request.failed`。usage 事件保留已捕获的上游计数并标记 `clientVisible=false`。中断的 200 响应不计入成功请求，也不计入 HTTP 5xx。

运行 `bash examples/plugins/redis-rate-limit/run.sh`，用两个真实示例插件进程、匹配的挂载配置、内存限额和模拟推理验证取消、429 零新增上游、升级和回滚。Linux 可直接运行，其他系统需安装 Docker。

## 6. 对比选池策略

Linux 下执行 `go test -v ./tests/e2e/full -run 'TestPolicyBaseline|TestRestrictedSelect'`。后者用本地 gRPC 测试插件，让两个网关并发使用不同配置过滤两个正权池。缺少成本提示时，测试选择器回退到唯一剩余候选。零权重池、已过滤池、未知或空 ID、超时及 Select 中途断连均验证零上游调用。提示字段收窄仅适用于 Select，不能推广到 Match 或 Filter。前者离线模拟 3,000 个等权请求，每十次用一次加权结果模拟提示缺失。平均值按成本单位、延迟提示毫秒数、容量单位排列。加权为（2.01，49.80，46.57），最低成本为（1.10，77.00，22.88），最低延迟为（2.90，23.00，31.88），最大容量为（2.00，50.00，85.88）。这些值来自池声明，不代表实测性能或账单。提示缺失时由选择插件决定回退策略，宿主拒绝非法结果。

## 试用独立 Score 脚手架

在隔离的 Unix 环境中，从仓库根目录执行以下命令。需要 Go 1.26.12 及
`sha256sum` 或 `shasum`。第三方构建与测试只能在隔离环境执行。

```bash
dir="$(mktemp -d)/my scorer"
scripts/plugin-tool.sh init demo-score "$dir"
scripts/plugin-tool.sh test "$dir"
(cd "$dir" && GOWORK=off go run .)
```

独立模块内含按校验和锁定的公开 Go 绑定，gRPC 等依赖需要 Go 模块代理或缓存。
请与 Core 分进程运行，避免重复注册描述符。
注册 `demo-score@v1` 时使用实现 ID `example/demo-score/1`。
按以下示例挂载 Score，将 `preferred` 换成池内的端点 ID。

```json
{"active":"demo-score@v1","config":{"preferredId":"preferred","weight":1,"optional":false}}
```

编译器会剥离 `weight` 和 `optional`，剩余空对象会转为空字节。
校验与评分都要求配置仅含一个非空白字符串字段 `preferredId`。
缺少字段或有未知字段会导致预热失败。匹配端点评 1 分，其余评 0 分。
目标不在候选中时，所有候选均为 0 分。

在 Linux 运行 `go test -count=1 -v ./tests/e2e/full -run '^TestScaffoldScoreRelease$'`，
可实际生成插件、通过 Admin 发布，并验证错误更新被拒后旧版仍能服务。

启动时打印私有 socket 路径。自定义 `-socket` 时，请在自己拥有的 0700 目录下指定未占用的路径。
收到 SIGTERM 后最多等待一秒，再强制停止未完成调用。示例限制入站 RPC 为 1 MiB。

运行 `scripts/test-plugin-tool.sh` 可用空缓存和竞态检测器验证 CLI。
生成的测试覆盖本地 RPC 和非法返回夹具。网关拒绝行为及上游调用次数需另跑 Linux E2E。
