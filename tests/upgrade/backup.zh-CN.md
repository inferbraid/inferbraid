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
