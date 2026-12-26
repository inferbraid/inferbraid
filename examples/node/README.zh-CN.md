# 追踪 OpenAI Chat 请求

[English](README.md) | 简体中文

使用 Node 22+ 和锁定的 OpenAI SDK 6.15.0。示例禁用重试，只打印状态码和宿主请求 ID。在仓库根目录运行自包含检查。

```sh
npm ci --prefix examples/node --ignore-scripts --no-audit
INFERBRAID_NODE_E2E=1 go test ./tests/e2e -run '^TestNodeSDK$' -count=1
go test ./internal/app -run '^TestCancelledStreamFinishesPinnedLease$' -count=1
```

第一项测试用临时 SQLite 和随机回环端口发布合成入口。本地反向代理设置虚拟 Host，注入伪造 ID。错误 Host（404）和错误密钥（401）均为零上游，每个获准请求均只到达模拟上游一次。流式测试还覆盖 gzip 协商，并验证 HTTP 200 后若上游未发 `[DONE]` 就正常断开，SDK 迭代也会报错。此时应丢弃不完整的回答，避免自动重放已到达上游的请求。SDK 通过 `.withResponse()` 或 `APIError.headers` 读取响应头，收到首段内容后取消流。独立租约测试在切版后取消旧流，检查上游停止、原持有者完成清理和排空。

## 使用已发布的本地入口

在 Models → Quick connect 核对 listener，有权限时点击 Verify release。核对同组已提交版本及入口和路由声明版本，当前组明确返回 converged=true 才显示已应用。false 表示未收敛，缺证时应用状态未知。构建 Dashboard 时通过 `VITE_DATA_BASE_URL` 指定对外协议和端口，单靠 listener 名称无法推导。使用具体入口域名和路径前缀，再追加 SDK 的 `/v1`。例如本地 OpenAI Chat 入口采用 API Key 认证、前缀 `/sdk`、端口 18080，可在本机 hosts 或本地 DNS 配置 `127.0.0.1 chat.example.test`。仅使用本地合成调用方密钥。

```sh
export INFERBRAID_BASE_URL=http://chat.example.test:18080/sdk/v1
export INFERBRAID_MODEL=mock-gpt INFERBRAID_KEY=configured-e2e-key
node examples/node/chat.mjs
node examples/node/chat.mjs --stream --cancel
```

404 时核对 DNS、TLS 域名、端口、前缀和代理 Host 转发。保留响应 X-Request-ID，关闭 SSE 缓冲并传播断连。401 时核对入口认证方式，禁止发送 Admin 令牌。在 Logs → Execution evidence 输入 namespace、发布组和请求 ID，可选填尝试 ID。未匹配 Host 没有授权入口上下文。缺少证据时无法还原版本。Explain 模拟支持的步骤，跳过外部评分。

在 Plugin Center → Manage declarations 按授权范围逐项读取声明和影响。冲突后重新加载并复核依赖。仅批准的 schema 和明确的 deny 策略允许编辑。Discard edits 恢复本地编辑前状态，删除未引用草稿需权限和版本条件。交另一位发布者预览。执行与影响视图依赖对应 Admin 支持。本地 mock 测试不代表生产验收。

## 四小时功能长稳验收

完成上面的 `npm ci` 后，仅在集成候选上运行一次。使用合并部署发布夹具、全新临时 SQLite 库、回环监听、合成 trusted 入口和测试请求租约。结果不代表生产吞吐能力。

```sh
report="$(mktemp -d)/sdk"
echo "$report/summary.json"
INFERBRAID_SDK_DURATION=4h INFERBRAID_SDK_REPORT="$report" \
  go test ./internal/app -run '^TestNodeSDKSoak$' -count=1 -timeout=4h10m
```

每秒计划一轮，串行执行 JSON、自然结束 SSE 和主动取消 SSE。完整流校验预期内容、停止原因和终止帧 `[DONE]`，按计划完整流数计算成功率，要求至少 99.9%。同机独立测量主动取消到上游停止、请求租约进入 OnFinish 的耗时，两者均须在 5 秒内。每次请求必须恰好到达上游一次并完成租约清理。报告每 60 轮更新，最多保留 20 个仅含序号、模式、原因的失败样本。验收要求命令成功、状态为 `passed_4h` 且至少完成 14,400 轮。使用 `3s` 等短时长最多得到 `smoke_only`。运行中的检查点不可作为通过证据。
