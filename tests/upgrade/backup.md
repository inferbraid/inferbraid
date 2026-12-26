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

The first run checks a schema dump at K0 (watermark 1), K1 revocation on the surviving source (2), and restore into a fresh database with the container's own tools. Refresh with minimum 0 returns stale state. Minimum 2 rejects it. Repeated source snapshots advance the local View without renewing freshness. Stale renewal fails, K0/K1 remain revoked and K2 remains unmarked. The copy retains request idempotency across reopen.

**The final command currently fails.** Reissuing K1 via Revoke assigns a new RevokedAt even at the same watermark. The surviving Store supplies the snapshot, and the test retains the input request. There is no demonstrated independent ledger recovery or zero data loss. Keep the copy offline.

For B1.R4 integration replace the reissue probe with authoritative recovery, repeat it and require exact equality. Verify unavailable ledger, stale trust roots and wrong-generation ACKs block admission before testing K1 rejection and K2 success. Traffic, mixed versions, migration across versions and performance remain untested.
