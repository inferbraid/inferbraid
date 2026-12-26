<p align="center">
  <img src="assets/logo/inferbraid-icon.svg" width="88" height="88" alt="InferBraid">
</p>

<h1 align="center">InferBraid</h1>

<p align="center">
  <strong>从自建推理到云端 API，应用代码不用改。</strong><br>
  一站式 AI 网关，路由、限流与观测可插拔。
</p>

<p align="center">
  <strong>自托管预设</strong> &nbsp; vLLM · SGLang · 其他兼容 OpenAI Chat 的推理框架<br>
  <strong>外部 API 预设</strong> &nbsp; OpenAI · DeepSeek · Qwen&nbsp;· 自定义 OpenAI 兼容接口
</p>

<p align="center">
  <a href="#运行本地示例">试用（无需 GPU）</a> ·
  <a href="#dashboard">Dashboard</a> ·
  <a href="#插件">插件</a> ·
  <a href="#架构">架构</a> ·
  <a href="docs/features.zh-CN.md">功能矩阵</a> ·
  <a href="https://github.com/inferbraid/inferbraid/releases">版本下载</a> ·
  <a href="README.md">English</a>
</p>

InferBraid 是一个开源 AI 推理网关。应用通过 OpenAI Chat 接口调用 `my-chat`。InferBraid 先选后端池，如果选中自托管池，再从池内选择推理副本。你可以在 Dashboard 调整这两级路由策略，应用始终使用同一个模型名。

**想先让少量请求试用新模型？** 把稳定池 `stable` 和灰度池 `canary` 的权重设为 90 和 10。预览并发布后，在请求日志中查看每次请求命中了哪个池。要把流量全部切回，只需发布一个仅指向 `stable` 的新修订。

![模型路由编辑器中，my-chat 的稳定池和灰度池权重分别为 90 和 10](assets/dashboard/weights.zh-CN.png)

## 快速开始

| 想做什么 | 从这里开始 |
| --- | --- |
| 没有 GPU 或模型服务账号，先发一条请求 | 运行下方的本地示例。 |
| 持续运行网关并配置模型 | 按[二进制或 Docker 部署指南](docs/quickstart.zh-CN.md)启动 Core，然后打开 [Dashboard](#dashboard)。 |
| 接入应用 | 参照 [OpenAI Node SDK 示例](examples/node/README.zh-CN.md)调用 JSON、流式接口或取消请求。 |
| 自定义路由策略 | 运行[独立评分插件](examples/plugins/l2-score-grpc/README.md)，在两个模拟后端之间选择副本。 |

### 运行本地示例

在 Linux 上准备 [Go 1.26.12](go.mod)、Make、Bash、Python 3 和 curl，在仓库根目录执行以下命令。

```bash
make build build-mock
bash ./examples/standalone/run.sh
```

脚本在本机启动 Core 和模拟模型，创建临时 SQLite 数据库，发布路由，再用测试密钥发起一次 Chat 请求。看到 `admitted=True` 和回复 `mock reply from mock-local: standalone hello` 即表示请求已打通。示例结束后，两个进程会自动退出。

### 调用已发布的模型

按[部署指南](docs/quickstart.zh-CN.md)发布 `my-chat`，将 `chat.example.test` 解析到网关地址（本机示例为 `127.0.0.1`）。网关通过 Host 匹配入口。安装 Node.js 22 和 npm 后，在仓库根目录用 Bash 运行以下命令。请使用获准调用 `my-chat` 的**调用方 API Key**，管理令牌和上游凭证留在服务端。

```bash
npm ci --prefix examples/node --ignore-scripts --no-audit
export INFERBRAID_BASE_URL=http://chat.example.test:8080/v1
export INFERBRAID_MODEL=my-chat
read -rs -p 'Caller API key: ' caller_key && echo
INFERBRAID_KEY="$caller_key" node examples/node/chat.mjs --stream
unset caller_key
```

[示例客户端](examples/node/chat.mjs)会打印 HTTP 状态码和请求 ID。流式请求收到 HTTP 200 后仍可能中断，请等到迭代正常结束。若中途报错，丢弃不完整的回答，先按请求 ID 排查再决定是否重试。

## Dashboard

Core 内置管理界面。部署指南中，管理地址为 `http://127.0.0.1:9090/`，推理端口为 `8080`。

| 任务 | 操作要点 |
| --- | --- |
| 接入模型 | 打开**快速接入向导**，选择外部 HTTPS API 或自托管副本。发布前核对后端池、入口和模型路由。 |
| 调整流量 | 保存草稿，预览后发布到指定发布组，再确认版本已收敛且数据面已准入。仅保存草稿不会影响现有流量。 |
| 排查请求 | 用 `--enable-telemetry` 开启内置遥测后，在**请求日志**里按请求 ID 查询命中的池。上游报告了 Token 用量时，日志也会显示对应计数。 |

<details>
<summary>查看快速接入向导</summary>

![快速接入向导提供外部 API 和自托管模型两条路径](assets/dashboard/setup.zh-CN.png)

</details>

## 插件

可以直接使用内置策略，也可以在 Linux 上独立运行 gRPC 插件进程。第三方插件通过本地 Unix 套接字和公开的 Protobuf 接口接入，无需重新编译 Core。

| 任务 | 扩展点 | 示例 |
| --- | --- | --- |
| 请求准入 | `L1.RequestAdmit` | [用 Redis 限制每分钟请求数和并发数](examples/plugins/redis-rate-limit/README.md) |
| 选择后端池 | `L1.Match`、`L1.Filter`、`L1.Select` | [筛选并选择符合条件的池](docs/plugins.zh-CN.md) |
| 选择副本 | `L2.Filter`、`L2.Score`、`L2.Pick` | [给副本评分](examples/plugins/l2-score-grpc/README.md)，再[选择目标端点](examples/plugins/l2-pick-grpc/README.md) |
| 导出用量 | `Observer.ConsumeEvents` | [异步发送脱敏事件](examples/plugins/usage-exporter/README.md) |

部署人员先安装并批准插件实现。在**插件中心**确认版本可发布，创建或核对版本声明，再把指定版本挂载到对应资源上，预览并发布。插件出现在目录里并不表示已经生效。版本固定和升级步骤见[插件开发指南](docs/plugins.zh-CN.md)。

<details>
<summary>查看 L2 插件目录</summary>

![插件中心区分可发布的 L2 策略和仅在目录中可见的实现](assets/dashboard/l2.zh-CN.png)

</details>

## 架构

控制面把配置编译为带版本的执行计划。数据面验证调用方身份，按本地计划处理请求。

1. **L1 选池**。根据模型路由，从符合条件的后端池中选一个，例如 `stable` 或 `canary`。
2. **L2 选副本**。在自托管池内选择副本。外部 API 池直接访问配置的 HTTPS 端点，跳过 L2。

![控制面、数据面、两级路由与插件边界](assets/architecture.svg)

单机部署可使用单进程和 SQLite。分离部署时，控制面和数据面通过 mTLS 同步，详见[架构指南](docs/architecture.zh-CN.md)。

## 网关选型

| 优先考虑的需求 | 可以先了解 |
| --- | --- |
| 保持模型名稳定，同时控制选池和副本调度 | [InferBraid 两级路由](docs/architecture.zh-CN.md) |
| 通过 OpenAI 风格的接口调用多家模型服务 | [LiteLLM](https://docs.litellm.ai/docs/) |
| 在 Envoy 和 Kubernetes 环境中管理 AI 流量 | [Agent Router（原 Envoy AI Gateway）](https://theagentrouter.ai/docs/) |

## 当前范围

建议从 OpenAI Chat 的 JSON 和 SSE 接口开始。Responses、Embeddings、Anthropic Messages、Gemini 和 Rerank 各自支持的能力子集见[功能矩阵](docs/features.zh-CN.md)。[离线候选包指南](docs/core-candidate.zh-CN.md)单独列出了该包较窄的验证范围。

示例和截图使用模拟后端。本轮未验证真实 GPU 引擎、同业性能对比、长时间稳定性和生产部署。

[参与贡献](CONTRIBUTING.md) · [反馈问题](https://github.com/inferbraid/inferbraid/issues) · [私下报告安全漏洞](SECURITY.md) · [Apache License 2.0](LICENSE)
