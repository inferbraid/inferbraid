# InferBraid

微内核、全插件化的双层（L1/L2）云原生 AI 推理网关。

> 当前仓库处于 Core 工程化落地阶段：**Operator 暂缓**；优先交付控制面/数据面、插件协议与内置插件。

## 文档

| 文档 | 用途 |
| --- | --- |
| [架构总纲](docs/inferbraid-architecture-design.md) | 资源模型与系统边界 |
| [开发指南](docs/inferbraid-development-guide.md) | 代码布局与验收门槛 |
| [组件开发手册](docs/inferbraid-component-development.md) | 组件协议与职责 |
| [插件开发手册](docs/inferbraid-plugin-development.md) | 九类插件与载体 |
| [支持矩阵](docs/inferbraid-support-matrix.md) | 设计 vs Mock/真实依赖证据；Gateway API/EPP 延后 |

## 快速开始

```bash
# 依赖：Go 1.26+、golangci-lint、Make
make tidy
make check
make build
./bin/inferbraid version
./bin/inferbraid serve --help
```

合并模式（开发/单机）：

```bash
./bin/inferbraid serve \
  --store sqlite:///tmp/inferbraid.db \
  --listen :8080 \
  --admin-listen :9090
```

该模式支持通过 Admin 写入声明、预览并发布执行计划；数据面在计划应用并获准入流后按配置提供推理服务。可运行的本地 Mock 示例见
[examples/standalone](examples/standalone/README.md)，该示例不使用 `--upstream`。

## 仓库布局

```
cmd/inferbraid/          # 进程入口
api/                     # Admin / Sync / Plugin / Plan 契约
sdk/go/                  # 对外 Go SPI（插件与 Store）
internal/control/        # 控制面
internal/dataplane/      # 数据面
internal/plugins/        # 内置插件与载体适配
operator/                # （延后）独立 Operator 模块
```

## 质量门禁

```bash
make fmt      # gofmt + goimports
make vet
make test
make test-e2e # 配置发布链路及隔离的 --upstream 演示链路
make test-perf # 本地 Mock 性能基线；报告写入 tests/perf/out/
make lint     # golangci-lint
make check    # 本地一键门禁
make ci       # CI 门禁（不改写格式）
```

`make test-perf` 数字仅对当次报告中的机器与负载有效，**不是**生产 SLO。支持声明以
[支持矩阵](docs/inferbraid-support-matrix.md) 为准；Gateway API / EPP 未支持。

本地冒烟（手动）：

```bash
./scripts/local-smoke.sh
# 或
make build build-mock
./bin/mockopenai --listen :18081 &
./bin/inferbraid serve --listen :18080 --admin-listen :19090 --upstream http://127.0.0.1:18081
```

## License

Apache-2.0
