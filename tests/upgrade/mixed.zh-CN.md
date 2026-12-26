# B2.1 控制面与数据面跨版进程验证

[English](mixed.md) | 简体中文

## 含 B1 准入门禁的开发版本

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
