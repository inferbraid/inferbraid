<p align="center">
  <img src="assets/logo/inferbraid-icon.svg" width="100" height="100" alt="InferBraid Logo">
</p>

<h1 align="center">InferBraid</h1>

<p align="center"><strong>可插拔的 AI 推理网关，内置两级路由。</strong></p>

<p align="center">
  <a href="#概览">概览</a> ·
  <a href="#核心特性">核心特性</a> ·
  <a href="#架构">架构</a> ·
  <a href="#快速开始">快速开始</a> ·
  <a href="#dashboard">Dashboard</a> ·
  <a href="docs/features.zh-CN.md">功能与路线图</a> ·
  <a href="https://github.com/inferbraid/inferbraid/releases">Releases</a> ·
  <a href="README.md">English</a>
</p>

## 概览

InferBraid 是面向自托管副本和外部模型 API 的开源 AI 推理网关。客户端使用稳定的模型名发起 OpenAI Chat 请求；部署方可以调整池间流量、替换上游模型或发布调度策略，无需改动客户端。

## 核心特性

- **面向全插件化设计**：协议、认证、路由等策略通过类型化阶段扩展，核心保留授权和传输校验。现在可以通过公开 Protobuf 和本地 Unix socket 接入 L1 `Match` / `Filter`、L2 `Filter` / `Score` / `Pick`，不改动或重编网关。
- **两级路由**：L1 选服务池，L2 在自托管池内选副本。外部 API 池跳过 L2。
- **版本化发布**：用 Dashboard、CLI 或 Admin REST 保存草稿、预览并发布。预热失败的候选不会覆盖生效计划。
- **JSON 与流式响应**：同一个 Chat 接口支持 JSON 和 SSE。
- **凭证分离**：管理令牌、调用方 API Key、上游凭证各有用途。网关不会把调用方密钥转给上游。

## 架构

![InferBraid 架构：版本化发布、双层路由与外置决策插件](assets/architecture.svg)

- **控制面**：管理配置、编译不可变的执行计划、协调发布，并独占配置库。
- **数据面**：鉴权、选池，必要时选副本，再向获准的上游转发请求。它使用本地计划，不为每次请求访问控制面。
- **插件运行时**：预热时加载计划指定的实现版本，按阶段传入必要字段；宿主在转发前校验路由结果。

控制面和数据面可运行在一个进程内，也可以拆分，通过 mTLS 同步。[架构指南](docs/architecture.zh-CN.md)详述组件职责、资源模型、发布与请求路径，以及开发接入方式。

## 快速开始

1. **部署 Core**：按[二进制或 Docker 快速部署](docs/quickstart.zh-CN.md)启动网关，在内嵌 Dashboard 配置并发布第一个模型。
2. **没有模型也能试用**：运行下方示例，它会发布计划并向本地 Mock 模型发送 Chat 请求。
3. **开发插件**：阅读[插件开发指南](docs/plugins.zh-CN.md)，运行 [L2 评分示例](examples/plugins/l2-score-grpc/README.md)，验证网关命中 `preferred` 副本。

在 Linux 上准备 `go.mod` 指定的 Go、Make、Bash、Python 3 和 curl，从仓库根目录执行：

```bash
make build build-mock
bash ./examples/standalone/run.sh
```

## Dashboard

Core 的发布二进制和 Docker 镜像内置管理 Dashboard，无需单独部署前端。通过 Admin 监听地址打开（[快速部署示例](docs/quickstart.zh-CN.md)为 `http://127.0.0.1:9090/`），即可管理调用方密钥，配置入口、模型路由和后端池，并预览和发布配置。

![InferBraid Dashboard 插件目录，展示插件阶段和可发布状态](assets/dashboard/plugin-catalog.jpg)

插件目录区分可发布的版本与仅注册、尚不可发布的实现。

<details>
<summary>查看更多 Dashboard 截图</summary>

**调用方 API Key**：管理调用凭证，查看密钥允许访问的入口和模型。

![调用方 API Key 及其授权范围](assets/dashboard/caller-api-keys.jpg)

**入口**：查看和配置网关接收推理请求的入口。

![Dashboard 中的 Chat 入口列表](assets/dashboard/entries.jpg)

**后端池**：配置上游，并为自托管池选择过滤、评分和最终选点阶段。

![创建自托管后端池时的 L2 调度链配置表单](assets/dashboard/backend-pool.jpg)

</details>

## 当前范围

从单机 SQLite、静态上游、OpenAI Chat JSON/SSE 和以上五个外置阶段开始。拆分 CP/DP 与 PostgreSQL 有独立的集成门禁。[功能与路线图](docs/features.zh-CN.md)列出了已实现、实验性及规划中的功能，以及上线前的验收项。Mock 测试不代表特定推理引擎兼容性或生产 SLO。

## 参与项目

阅读 [CONTRIBUTING](CONTRIBUTING.md) 了解开发环境和测试，或在 [GitHub Issues](https://github.com/inferbraid/inferbraid/issues) 反馈问题、提出插件想法。漏洞请按 [安全政策](SECURITY.md) 私下报告。

## 许可证

[Apache License 2.0](LICENSE)
