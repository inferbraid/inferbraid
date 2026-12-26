# B2.1 控制面与数据面跨版进程验证

[English](mixed.md) | 简体中文

## 引入冷启动门禁后的候选兼容表

**两个方向均在新建 SQLite 上通过。** A 为 B1，B 为 A 在本地叠加含 #52 的 #56 分支 P。每向运行一次，使用独立进程、临时 mTLS 身份、静态调用者和回环 mock，仅中断控制链路。表中为推理 HTTP 状态码 / 新增上游调用数，就绪状态码与推理相同。从确认交换被丢弃且就绪失败后计时。

| CP / DP | 已连接 | +6 秒 | +31 秒 | 首次重连 | 再次重连 |
| --- | --- | --- | --- | --- | --- |
| A / B | 200 / 1 | 503 / 0 | 503 / 0 | 200 / 1 | 200 / 1 |
| B / A | 200 / 1 | 503 / 0 | 503 / 0 | 200 / 1 | 200 / 1 |

两向均应用已发布计划。会话 1/2/3 的 DP 刷新下限为 0/1/2，准入证明水位为 1/2/2，准入代次均为 1。标记仅撤销未使用的凭据。这些采样无法确定持续暴露上限，也未覆盖已有状态的 Store 重启。

在仓库根目录使用本地受信提交和缓存依赖。临时提交 ID 取决于 Git 元数据，复核叠加树和脚本打印的集成二进制摘要。叠加提交仅留本地。

```bash
A=8cc75db7442c91ef9c81dce1d3721a67588185b1
P=7e8dc3e8e9d01cb812987ce4c3c9fbb3415dde2c
T=$(git merge-tree --write-tree "$A" "$P")
test "$T" = 4fefac13679ba1535b2ab4709ba8731ebcae1ffc || exit 1
B=$(git commit-tree "$T" -p "$A" -p "$P" -m 'Local B2.2 mixed process drill')
tests/upgrade/mixed.sh "$A" "$B"
```

```text
Go 1.26.12 darwin/arm64
B local commit aab1265c9f896be6b773b508a12b6d15eeb190b1
A sha256=e44f1c5f2ddd99ba33b04597899cc2af504c6edb7e26112d321a84c1e321862b
B sha256=3daf891d2e4cf5693cf2632b57adf0f61fb2e35911670223abc3c74effca43a6
```

### 分接口兼容边界

| 接口 | 证据与决策 |
| --- | --- |
| CP/DP 线协议与错误 | 上表只覆盖共用计划的同步、准入与断联。须具备 `split-ingress@v1`。下文早期拒绝用例中旧 DP 即使已 Apply 仍收到 `split_ingress_required`，不得接流。 |
| Go 与插件线协议 | A/B 的 `sdk/`、`api/` 无差异，两端集成程序分别构建。未交叉验证外部 Go 调用方、插件 RPC 版本或独立插件二进制。 |
| 配置与租约 | 保留共用计划和固定版本的插件实现。[Redis 演练](../../examples/plugins/redis-rate-limit/migration.zh-CN.md)采用同一构建先后启动的客户端，续租和释放均未退还 RPM。遗留键格式不能混用。 |
| Admin 与 UI | 下文早期浏览器和 HTTP 证据覆盖共用 UI 构建及部分错误。未对本次 A/B 重跑浏览器，也未验证独立 UI 版本差异。 |
| Store | 本组合无 schema 增量。[PG16 人工切换](cp-cutover.zh-CN.md)使用早期组合及冻结源见证。未验证 schema 降级或自动接管。 |

### Admin 分版本证据

B1 `932dd405` 与其叠加 P 的树 `b604f29a` 共用 dashboard 树 `e27d8808` 和同一 JS 构建。两个 UI/Admin 方向以独立 Chrome 上下文、临时 SQLite、合成角色和 mock 模型验证读者删除与跨域拒绝（403）、草稿编辑及旧版本重载（412）、关闭采集（503）和拆分模式 gRPC 状态（501）。日志页 501/503/404 提示使用注入响应。原首屏 50 条返回游标 1，漏掉 ID 1。

B1 `1a35aff292b8fcf1340885ef271c933a4c9cab2b` 与其叠加 P 的树 `8e81f81c471bbee17f0c6f31abdcf268f7f9da48` 仅复测分页。两向复用上述 UI。固定作用域和时间窗口，首屏 ID 51 至 2 返回游标 2，末页仅 ID 1。50 + 1 条与单页 51 条对照逐项一致，跨命名空间或跨组复用游标返回 403。同一 SQLite 遥测库按 B1 → 叠加版 → B1 分时启动，新会话经 HTTP 沿用相同窗口与游标续读，首次写入后无新增上游调用。**修复前的错误游标 1 须回首页重新分页**，沿用仍可能返回 200 空页。未覆盖 PostgreSQL 分页、自动修复游标或 A 后续的聚合写入改动。

### 升级与回退顺序

1. 先扩读再启用新写入。保持两版均能读取 Store，保留独立一致的权威副本。按共用能力核对 Admin 权限、错误处理、游标和插件配置。
2. 先预热兼容的替换 DP，核实会话、计划和水位，再通过真实入口[隔离并排空](../../deploy/upgrade/README.md)旧实例。**任何已有状态的拆分 CP 冷启动**（含回退）前都要隔离旧节点、阻止旧写者继续写入。源和目标保持冻结直至验证与启动完成。使用新的外部代次、可信 CA，并为每台 CP 单独提供独立源见证。Admin `/readyz` 为 200、新会话准入且请求验证通过后才接流，管理可读和控制存活均不足以证明就绪。旧库删除 CallerKey 后可对完全一致的副本做见证。缺少删除回执时须获取完整的最新副本，禁止猜测重放。
3. 在已验契约内切换 Admin 客户端。保留旧插件处理在途请求和租约清理。Redis 格式双向切换均须停接新请求、续租至排空、等待所有租约消退且距末次准入至少 60 秒，确认旧键为空后整体切换，不得清库。全部接流节点支持后再启用新功能。回退窗口结束且旧 CP 下线后才收缩 schema。
4. 回退先发布新的兼容修订，停止不兼容写入，将 Admin 和插件退回共用契约，再按同一见证门禁恢复兼容 CP，并逐台排空替换 DP。保留最新 Store、撤销、CallerKey 及准入水位。若旧版无法读取或维持门禁则停止回退。未验证实际集群回退和最终相邻发行版。

## 早期含 B1 准入门禁的开发版本

A 为 B1 开发提交。P 为尚未集成 B1 的独立 B2 改动，提供缺少新能力的旧 DP。B 为 A 与 P 在本地的叠加。以下命令使用本地受信对象复现，不切换分支、不发布叠加提交。

```bash
A=9f11ef7c74e990236b065301cd708d9e1185fc69
P=b5258caf03a29ffbcece1b1db4df13873a65a49d
T=$(git merge-tree --write-tree "$A" "$P")
B=$(
  export GIT_AUTHOR_NAME=Fixture GIT_AUTHOR_EMAIL=fixture@example.test
  export GIT_COMMITTER_NAME=Fixture GIT_COMMITTER_EMAIL=fixture@example.test
  export GIT_AUTHOR_DATE=2026-12-26T00:00:00Z GIT_COMMITTER_DATE=2026-12-26T00:00:00Z
  git commit-tree "$T" -p "$A" -p "$P" -m 'Local B1 plus B2 drill'
)
tests/upgrade/mixed.sh "$A" "$B"
tests/upgrade/mixed.sh --expect-rejection "$A" "$P"
tests/upgrade/mixed.sh --expect-rejection "$B" "$P"
```

```text
Go 1.26.12 darwin/arm64
B local commit b2c2c3de51512d4f4ab387ce692ffbc2ba18070a
B tree         279cb8a0f52c98f32ac5f1903f1ebe670f8e6597
A sha256=938ed30bff4756a9dee84125fdc658891370d46bab44be966008c1bce0a98f7f
B sha256=912cc6d68ecda63e4e6edd48ad5d0b8c24f4b452162878b8add00d411de0d107
P sha256=f1d1598139f150eadb9357586a7c274d69aedddba8915540565514b3d6645176
```

**A/B 和 B/A 双向功能检查均通过。** 两向均应用发布版本，有效请求返回 200、各到达 mock 一次。断联约 6 秒和 31 秒时，就绪与推理均返回 503、零新增调用。两次重连均恢复 200、各调用一次。会话代次 1/2/3 的最低撤销水位为 0/1/2，收到的准入证明水位为 1/2/2，准入代次保持 1。

**A/P 和 B/P 仅通过预期拒绝检查，禁止混跑。** 该参数只用第一份构建启动 CP、第二份启动 DP。旧 DP 已应用版本，Hello 未声明 `split-ingress@v1`。两份 CP 均返回准入 NACK `split_ingress_required`，无授权消息、准入证明或持久化准入。就绪和推理均返回 503，mock 零调用。超时不能算通过。反例 A/B 用此参数运行时因实际获准入而失败。

A 升 B 时先保持计划兼容，预热替换 DP 并验证准入，经真实入口隔离和排空旧实例后再滚动 CP，持续保证权威刷新。所有接流宿主均支持后才启用新能力。退回前先发布新的兼容修订，保持撤销和代次水位不倒退，再在已验证的能力范围内依次替换 CP、DP。不得回退到 P 接流或绕过门禁。从不具备该能力的旧集群迁移时应独立部署具备能力的 CP/DP，切流前隔离旧路径。真实切流、回退及最终 B1/B2 构建仍待验证。

## 强制能力门禁之前的历史验证

**下列两个开发提交双向均禁止混跑。** 两个方向都完成了发布同步，但都没能同时满足接流和隔离要求。这是验证工具，最终相邻 B1/B2 版本仍须重跑。

在仓库根目录使用已缓存的 Go 依赖、Bash、Python 3 和 shasum。仅使用受信本地提交。以下命令二选一，第一种从本地归档独立编译两份集成测试程序，第二种指定具有相同进程入口的两份受信 `go test -c ./tests/integration` 构建。预构建文件与提交的对应关系由调用方确认，脚本在启动前逐一核对副本 SHA-256。未覆盖发行版 CLI。

```bash
A=ecf18551fc12e934064f0e7a82289a917e89b051
B=e663c5530a9b69f5a428eeedf99065beaa1eeca4
tests/upgrade/mixed.sh "$A" "$B"
```

```bash
tests/upgrade/mixed.sh "$A" "$B" "$BIN_A" "$SHA256_A" "$BIN_B" "$SHA256_B"
```

```text
Go 1.26.12 darwin/arm64
A sha256=f5e6b2dbb37938bbd42f67aaf3e9915e316ad0f21a471b7db7c81d25a2f864ae
B sha256=0fc0025170383cb92316e9551ee730469b0a1f3b8b19be417892b01ca4db84fb
```

## 实测结果

每格为推理 HTTP 状态码 / 新增 mock 调用次数。双向混跑命令退出码为 1。B/B 为单独运行的同版对照。

| CP / DP | 在线 | 断联约 6 秒 | 断联约 31 秒 | 两次重连 |
| --- | --- | --- | --- | --- |
| A / B | 503 / 0 | 503 / 0 | 503 / 0 | 每次 503 / 0 |
| B / A | 200 / 1 | 200 / 1 | 200 / 1 | 每次 200 / 1 |
| B / B | 200 / 1 | 503 / 0 | 503 / 0 | 每次 200 / 1 |

A 控制面确认了 Apply 和准入，但没有发送准入证明，B 数据面持续拒绝。B 控制面发送了证明，A 数据面断联期间就绪探针已返回 503，推理仍到达上游。启用新能力前须遵守[宿主兼容检查](../../deploy/upgrade/README.md)。

Go overlay 仅向当前集成测试加入驱动程序。每个方向通过各自的 TestInferBraidProcess 启动独立 CP 和 DP，使用临时证书、全新 SQLite 文件、合成静态调用身份和回环模型。回环代理两端均用 mTLS，观察交换元数据并中断控制请求，Admin 仍可用。确认请求已中断且就绪探针不可用后开始计时。

Admin 在 DP 启动前和断联期间分别撤销未使用的凭据版本。三组的会话代次均为 1/2/3，DP 刷新请求携带的最低撤销水位均为 0/1/2。第二次重连用于让刷新周期较长的版本也主动报告。相同已应用计划下，准入代次保持为 1，符合不倒退要求。采样未覆盖目标密钥拒绝、连续暴露时限、流排空、真实入口、Store 迁移、插件及回退。候选版联测时替换两份 SHA，保留输出的摘要和测试结果。
