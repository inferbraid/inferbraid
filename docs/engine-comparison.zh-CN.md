# 队列路由对照

[English](engine-comparison.md) | 简体中文

## 离线契约

[vLLM 0.10.2 指标说明](https://docs.vllm.ai/en/v0.10.2/design/metrics.html)将 `vllm:num_requests_waiting` 定义为等待请求数（Gauge）。该版本仅用于固定合成格式，尚未验收真实镜像。每个副本只接受一条非负整数序列，零有效。适配器也接受下划线别名，多条冲突时撤回该指标。

默认每 5 秒采集一次。年龄从宿主批次开始计时，与到达时间和引擎刷新周期无关。满 15 秒即过期。按池视图、端点 ID 和代次精确查找。vLLM 批次完成时，失败或超时的端点撤回映射样本。整批取消时不发布，旧样本按原时间过期。

在仓库根目录使用 Go 1.26.12 运行。

```sh
go test -count=1 ./internal/dataplane/pipeline -run '^TestOfflineEngineComparison$'
go test -count=1 ./tests/e2e/full -run '^Test(EngineLoadGateway|ExternalProtobufScorerThroughAdminRelease)$'
```

固定 L1、两个端点、64 个请求 ID 和加权 Pick，对照等权、可选队列 Score（1 / (1 + 等待数)）和静态等分桩。A 积压 99 个请求时应有更多请求选 B。均衡、缺样、超时、过期、换代和小数计数应逐次复现基线选择。另用模拟网关分别验证引擎选择和外置 Protobuf Score。缺失必需能力时拒绝 Prepare，必需评分器失败时拒绝请求。

## 宿主证据

按版本、请求、尝试及适用的挂载关联私有归因记录。每条 `engine_lookup` 摘要记录最老有效样本或首个查找失败项，包含指标、来源、端点、代次及已知的毫秒年龄。撤回年龄从撤回时刻算起，缺失只代表没有匹配键，两者都不能证明超时。`score_skipped` 记录可选阶段空结果或降级，其他阶段仍可能参与。`target_selected` 记录发送前选中的代次。插件自报另存，不能从分数或记录丢失推断回退。

宿主在同一把读锁下为每个候选查两个来源键，最多 512 个候选。解锁后复用有界非阻塞缓冲区发布。未扩展候选动态字段或外置信号协议。

## 真实实验待验

用[冻结任务](../tests/perf/p1/README.md)驱动 [TestP1Replay](../tests/perf/p1_driver_test.go)，分别对接预先配置好的各组网关。驱动不会部署副本。固定两台同型 GPU、引擎镜像摘要、模型版本、核验过的指标单位和周期、L1 和候选代次。用独立构建的仓外静态评分器替换桩。在共同可持续容量的 60% 和 90% 下对照均衡与单端积压，并复测故障。保存延迟、吞吐、错误、队列偏斜、GPU 利用率和归因丢失的原始记录。配对实验和护栏通过前不作性能或生产结论。以新 revision 恢复静态路由。
