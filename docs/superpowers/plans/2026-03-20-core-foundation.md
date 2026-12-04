# InferBraid Core Foundation Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 建立可编译、可测试、可 lint 的 InferBraid Core 工程骨架：契约层、Go SPI、控制面/数据面骨架、内置插件注册，不含 Operator。

**Architecture:** 单 Go module `github.com/inferbraid/inferbraid`；公开契约在 `api/` 与 `sdk/go/`；实现在 `internal/`；`cmd/inferbraid` 装配合并模式。先交付可运行的 `serve`（SQLite + 本地 DP）与契约测试夹具，再迭代完整发布/同步状态机。

**Tech Stack:** Go 1.25+、Protobuf（buf）、OpenAPI 占位、SQLite store、golangci-lint v2、Make、标准库测试。

**Non-Goals（本阶段不做）：** Operator、Dashboard、完整生产无损升级编排、全部供应商适配器、计费。

---

### Task 1: 工程基线

**Files:**
- Create: `go.mod`, `Makefile`, `.golangci.yml`, `.gitignore`, `README.md`, `LICENSE`
- Create: `scripts/check.sh`

- [ ] 初始化 module、Make 目标（`build`/`test`/`lint`/`fmt`/`generate`/`vet`）
- [ ] 配置 golangci-lint（开源项目常见严格规则，可渐进收紧）
- [ ] `make test` / `make lint` 在空骨架上可运行

### Task 2: SDK SPI 与插件运行时接口

**Files:**
- Create: `sdk/go/plugin/*.go`, `sdk/go/store/*.go`, `sdk/go/meta/*.go`
- Test: `sdk/go/plugin/*_test.go`

- [ ] 定义九类插件阶段接口骨架（含 `L1.RequestAdmit`）
- [ ] 定义插件清单、版本、错误分类、租约句柄类型
- [ ] Store SPI（事务/CAS/一致读）放 `sdk/go/store`

### Task 3: API 契约骨架

**Files:**
- Create: `api/plugin/v1/*.proto`, `api/sync/v1/*.proto`, `api/plan/v1/*.proto`
- Create: `api/admin/v1/openapi.yaml`（最小路径表）
- Create: `buf.yaml` / `buf.gen.yaml`（若引入 buf）

- [ ] Proto 服务与消息与文档对齐（可先逻辑字段，后续冻结编号）
- [ ] 生成或手写最小 Go 类型包，保证 `go test ./...` 通过

### Task 4: Control Plane 骨架

**Files:**
- Create: `internal/control/**`
- Test: store 与编译器最小单测

- [ ] Admin HTTP 路由骨架（健康、版本、资源 stub）
- [ ] SQLite Store 驱动实现最小事务接口
- [ ] 编译器/发布协调器接口与空实现

### Task 5: Data Plane 骨架

**Files:**
- Create: `internal/dataplane/**`
- Test: pipeline 阶段顺序单测

- [ ] 请求管道阶段顺序（匹配→鉴权→RequestAdmit→L1→L2→执行）
- [ ] 受控传输接口与发送状态枚举
- [ ] 本地计划应用/快照 RCU 占位

### Task 6: 内置插件与注册

**Files:**
- Create: `internal/plugins/**`
- Test: 注册与鉴权/协议最小行为测试

- [ ] `api-key`、`passthrough`/`json-passthrough`、`weighted`、`healthy`、单端点 HTTP/SSE 执行器、sqlite store、prometheus observer 骨架
- [ ] `openai-chat` 最小编解码（非完整 SSE 工具流）
- [ ] 通过 `init`/显式 Register 挂到 registry

### Task 7: `cmd/inferbraid` 与验收

**Files:**
- Create: `cmd/inferbraid/main.go`
- Create: `tests/integration/smoke_test.go`（可选 build tag）

- [ ] `inferbraid version` / `inferbraid serve --help`
- [ ] 合并模式启动（admin + data listen）
- [ ] `make build test lint` 全绿
