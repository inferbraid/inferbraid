# Beta.2 B2.1 PostgreSQL 备份演练

[English](backup.md) | 简体中文

在仓库根目录运行，使用本机 Docker 和已缓存的 postgres:16 镜像。仅限回环临时实例和合成数据。跳过测试不计入验收。

```sh
(
  set -eu
  id=$(docker run --pull=never --rm -d --label inferbraid.recovery=b2 \
    -e POSTGRES_USER=drill -e POSTGRES_DB=b2_source -e POSTGRES_HOST_AUTH_METHOD=trust \
    -p 127.0.0.1::5432 postgres:16)
  trap 'docker stop "$id" >/dev/null' EXIT
  for i in $(seq 1 30); do
    docker exec "$id" pg_isready -h 127.0.0.1 -U drill -d b2_source && break
    sleep 1
  done
  export INFERBRAID_TEST_RECOVERY_CONTAINER="$id"
  export INFERBRAID_TEST_POSTGRES_DSN="postgres://drill@$(docker port "$id" 5432/tcp)/b2_source?sslmode=disable"
  go test ./tests/upgrade -run '^TestPostgresBackupRevocationReplay$' -count=2 -v
  INFERBRAID_REQUIRE_EXACT_RECOVERY=1 go test ./tests/upgrade -run '^TestPostgresBackupRevocationReplay$' -count=1 -v
)
```

两条命令默认均要求严格相等。设置环境标记后，缺少专属容器也会失败。用 `go test ./internal/control/revocations -count=1` 验证过旧、分叉、缺证与错代拒绝。

容器在 K0 撤销后（水位 1）备份独立 schema。存活权威源随后两次撤销 K1（水位 2 和 3），后一次较弱的命令保留原取消期限。新库还原备份后，最低水位为 0 时 Refresh 返回备份，指定 3 时拒绝。应用 View 快照不会恢复请求历史或续期。

### 离线恢复契约

冻结受信存活权威源的配置及全部写入，副本保持停服隔离。独立确认发布组、恢复代次与已确认的精确水位。演练显式固定这三项输入。调用方提供恢复代次，导入时再次比对，Store 无法认证其真实性。冻结或信任失效后须丢弃已读取的账本。

使用 `revocations.ReadOfflineLedger` 和 `OfflineLedger.RestoreOffline`，传入副本协调器的事务水位回调。两端均需非空的当前格式账本、保留操作者的原始 Admin 审计和匹配的发布门禁。缺少前缀时无法证明历史连续。逐项核对前缀中的原始请求、生效记录与审计后，在同一事务中复制账本、补齐审计并推进门禁。演练在门禁写后注入故障并检查回滚，随后逐字节比对账本和审计，重开后验证请求重试和重复恢复。后续检查前须丢弃缓存的协调器。

**离线副本仍须隔离。** 仅凭账本相等不能授权接流。以下演练单独验证恢复后的准入。

## B1.R4 恢复后准入

**本地单次运行六项通过**，使用 Go 1.26.12 darwin/arm64 和 PostgreSQL 16.16。请在仓库根目录使用两个受信本地提交、缓存的 Go 依赖和本地 postgres:16 镜像。脚本用临时索引将当前工作区的两个测试驱动加入叠加树后构建，创建一次性回环容器，每例恢复到独立新库，只运行 TestRecoveryAdmission。日志摘要对应本次含耗时的输出。

```bash
tests/upgrade/recovery-admission.sh \
  bcbfc53ec354197448c3f9fee85a869f99db680e \
  2edbf990f258a6ae6f20acf4ccc5f03a1d50a6cc
```

```text
B1 tree        74e7adf1cffa7ec33cfe59ba22ade582fd79c2e6
Merged tree    9b480555d654916050911e4c735e1b0990374110
Test tree      117387a902243a7985a6e2a95a467d3317f33e04
Binary SHA-256 c4381aaeadd476bef3447e0434a9d96aba03bbccf768661d69bb39d5f76bd14b
Log SHA-256    f4444e9b9ffb7c85ca0ecfc1674aef021e7ff55bd3e4c3e3a67629c638dc4a77
```

托管 K1 和静态 K2 初始均返回 200，各调用 mock 一次。备份后删除 K1，另行撤销凭据版本，停写后源库撤销水位为 2，CallerKey 代次为 3。各副本均从水位 1、代次 2 开始。检查点和一次性 Unix 见证均取自独立冻结源。账本不可用时关闭见证使用的源库句柄，缺检查点时不提供恢复配置，仅恢复账本时保留落后的 CallerKey 状态。末三例都调用两项离线恢复操作，重开副本后核对两份历史。测试未在副本上重新执行删除命令。

六例中控制监听器存活探针和经认证的 Admin 读取均返回 200。写入探针重试第二条撤销命令。CP 列依次为 Admin 就绪、写入、控制交换状态码。密钥列为推理 HTTP 状态码 / 新增 mock 调用数。

| 场景 | 撤销水位 / 密钥代次 | CP | DP 状态 / 就绪 | K1 | K2 |
| --- | --- | --- | --- | --- | --- |
| 账本不可用 | 1 / 2 | 503 / 503 / 503 | 无会话 / 503 | 503 / 0 | 503 / 0 |
| 缺检查点 | 1 / 2 | 503 / 503 / 503 | 无会话 / 503 | 503 / 0 | 503 / 0 |
| 仅恢复撤销账本 | 2 / 2 | 503 / 503 / 503 | 无会话 / 503 | 503 / 0 | 503 / 0 |
| 双方仍信任旧 CA | 2 / 3 | 503 / 503 / 503 | 无会话 / 503 | 503 / 0 | 503 / 0 |
| Applied 会话错误 | 2 / 3 | 200 / 202 / 200 | Pending / 503 | 503 / 0 | 503 / 0 |
| 完整追平 | 2 / 3 | 200 / 202 / 200 | Ready / 200 | 401 / 0 | 200 / 1 |

旧根场景双方仍可使用旧 CA 完成 mTLS，检查点固定当前根。代理记录真实 CP 响应，仅在错代场景修改 Applied 会话。CP 返回 `stale_session`，会话 3 未获准入。推理均直达 DP。成功场景中会话 1、准入代次 1 与水位 2 的证明匹配，DP 最低刷新水位从 0 升至 2。发布门禁和密钥代次均未倒退。

此前 9f11ef7c / 35c8c704 的前三例曾放行已删除的 K1。本次通过依赖新版 B1 运行时及其 CallerKey 恢复支持，覆盖冻结源、五分钟有效的检查点和一次可证实的删除。未验证任意密钥变更历史、生产 RPO、长时间隔离或真实切流。
