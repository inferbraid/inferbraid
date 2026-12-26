# Beta.2 B2.1 PostgreSQL backup drill

English | [简体中文](backup.zh-CN.md)

Run from the repository root with a local Docker daemon and cached postgres:16 image. Use only a disposable loopback instance with synthetic data. A skipped test provides no evidence.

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

Both commands require exact equality. The environment flag also fails when the dedicated container is missing. Run `go test ./internal/control/revocations -count=1` for stale, divergent, incomplete and wrong-generation cases.

The container dumps the isolated schema after K0 (watermark 1). The surviving authority then revokes K1 twice (2 and 3). The weaker command retains the earlier cancellation deadline. A fresh database restores the dump. Refresh with minimum 0 returns the backup, while minimum 3 rejects it. Applying a View snapshot never restores the command history or renews freshness.

### Offline contract

Freeze configuration and all writes on the trusted surviving authority. Keep the restored copy stopped and isolated. Independently establish the group, recovery generation and exact acknowledged watermark. The test fixes these inputs explicitly. The generation is supplied by the caller and checked again on import. The Store does not authenticate it. Discard the ledger if the freeze or trust expires.

Use `revocations.ReadOfflineLedger` and `OfflineLedger.RestoreOffline` with the copy coordinator's transactional watermark hook. Both sides require a nonempty current-format ledger, original attributed Admin audits and a matching release gate. A missing prefix cannot prove continuity. The operation checks every original request, effective record and audit in the prefix. It copies the ledger and missing audits and advances the gate in one transaction. The drill injects failure after the gate write, checks rollback, then verifies exact ledger and audit bytes, retries and repeated recovery after reopening. Discard cached coordinators before subsequent checks.

**Keep the copy offline.** B1.R4 still needs trust-root verification, unavailable ledger and wrong-generation ACK admission barriers, K1 rejection and K2 success. This drill establishes no independent disaster recovery, production RPO, traffic, mixed-version migration or performance result.
