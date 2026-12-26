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

第一轮在 K0 撤销后（水位 1）备份独立 schema，在存活的源库撤销 K1（水位 2），用容器内配套工具还原到新库。最低水位为 0 时 Refresh 返回旧状态，指定 2 后拒绝。重复应用源库快照使本地 View 追平，未延长新鲜度。旧快照续期失败，K0/K1 保持撤销，K2 未标记。副本重开后重复请求仍幂等。

**最后一条命令当前失败。** 通过 Revoke 重提 K1，水位相同但 RevokedAt 被重新赋值。快照来自存活的 Store，原请求由测试保留。独立账本恢复与撤销零丢失仍未证实，副本须保持离线。

B1.R4 联测时将重提请求替换为权威恢复入口，重复执行并要求记录完全一致。先验证账本不可用、旧信任根、错代 ACK 均阻断接流，再验证 K1 拒绝与 K2 成功。未验证接流、混版、跨版本迁移与性能。
