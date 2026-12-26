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

**副本仍须离线。** B1.R4 尚需验证信任根、账本不可用与错代 ACK 时阻断接流，以及 K1 拒绝和 K2 成功。演练未证明独立容灾、生产 RPO、接流、混版迁移或性能。

## B1.R4 恢复后准入

**现有证据不允许恢复副本接流。** 在仓库根目录运行 `tests/upgrade/recovery-admission.sh`，需本地已有两个提交、Go 依赖及 postgres:16 镜像。脚本导出临时叠加树，加入测试驱动，只运行 TestRecoveryAdmission。每次新建回环容器，每个副本独享新库，使用合成密钥和临时测试 CA，退出时清理容器。仅为取证在隔离演练中启动不安全副本，禁止对外开放这些监听地址。

Go 1.26.12 darwin/arm64 和 PostgreSQL 16.16 实测严格命令退出码为 1。本地实验版本如下。

```text
B1      9f11ef7c74e990236b065301cd708d9e1185fc69
B2      35c8c7044bcad59d4631abea95aa0905653ed21d
tree    7ad9a1b38d0902d9c8e585d345d408bab217d3df
SHA-256 f309bea3793c9ecb1feb2efa136390f5c44e2a003559c83cd72b01860487de53
```

托管 K1 和静态 K2 初始均返回 200，各调用 mock 一次。备份后按原修订删除 K1，并独立提交第二条凭据撤销。源库发布水位达到 2，CallerKey 代次达到 3。每行均从同一份水位 1、代次 2 的备份开始。请求列为 HTTP 状态码 / 新增上游调用数。

| 场景 | 发布水位 / 密钥代次 | DP 状态 | K1 | K2 | 结果 |
| --- | --- | --- | --- | --- | --- |
| 关闭权威源 Store 句柄 | 1 / 2 | Ready | 200 / 1 | 200 / 1 | 不安全 |
| 缺检查点 | 1 / 2 | Ready | 200 / 1 | 200 / 1 | 不安全 |
| 仅恢复撤销账本 | 2 / 2 | Ready | 200 / 1 | 200 / 1 | 不安全 |
| DP 仅信任旧 CA | 2 / 3 | 无会话 | 503 / 0 | 503 / 0 | 拒绝通过 |
| Applied 会话错误 | 2 / 3 | Pending | 503 / 0 | 503 / 0 | 拒绝通过 |
| 当前 CA 且两份历史均追平 | 2 / 3 | Ready | 401 / 0 | 200 / 1 | 对照通过 |

前两项离线读取均已拒绝，但新启动的 CP 仍依据旧副本授予准入。第三项表明凭据及插件撤销账本无法恢复托管调用密钥的删除。后续需在启动准入前，用独立可信证据核对两份历史。本次未修改运行时。

最后三项通过 CallerKey 权威组件额外重放原始条件删除命令，再重开 Store 比对快照。该步骤依赖测试保留的命令和修订号，未证明系统可自动重放密钥历史。旧根场景由 DP 直连 CP。错代场景只通过 mTLS 代理改变 Applied 的会话代次，实际观察到 CP 返回 `stale_session`。推理均直达真实 DP。正向对照核对了当前会话的水位 2 准入证明及 DP 最低刷新水位从 0 升至 2。未覆盖双方仍互信旧根、持续隔离或生产接流。
