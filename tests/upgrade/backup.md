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

## B1.R4 admission after restore

**Do not admit a restored copy on this evidence.** Run `tests/upgrade/recovery-admission.sh` from the repository root with both commits available locally, cached Go dependencies and a cached postgres:16 image. The script exports a temporary merged tree, adds the test drivers and runs only TestRecoveryAdmission. It creates a new loopback container, one database per copy, synthetic keys and temporary test CAs. It removes the container on exit. The test intentionally boots unsafe copies only inside this isolated drill. Never expose those listeners.

The strict command exited 1 on Go 1.26.12 darwin/arm64 and PostgreSQL 16.16. The following inputs identify the local experiment.

```text
B1      9f11ef7c74e990236b065301cd708d9e1185fc69
B2      35c8c7044bcad59d4631abea95aa0905653ed21d
tree    7ad9a1b38d0902d9c8e585d345d408bab217d3df
SHA-256 f309bea3793c9ecb1feb2efa136390f5c44e2a003559c83cd72b01860487de53
```

Both managed K1 and static K2 initially returned 200 with one mock call each. The dump predates the conditional K1 deletion and a second independent credential revocation. The source reached release watermark 2 and CallerKey generation 3. Each row starts from the same dump at 1 and 2. Request cells show HTTP status / additional upstream calls.

| Case | Gate / key generation | DP state | K1 | K2 | Result |
| --- | --- | --- | --- | --- | --- |
| Source Store handle closed | 1 / 2 | Ready | 200 / 1 | 200 / 1 | Unsafe |
| Checkpoint absent | 1 / 2 | Ready | 200 / 1 | 200 / 1 | Unsafe |
| Revocation ledger only | 2 / 2 | Ready | 200 / 1 | 200 / 1 | Unsafe |
| DP trusts only old CA | 2 / 3 | No session | 503 / 0 | 503 / 0 | Rejected |
| Wrong Applied session | 2 / 3 | Pending | 503 / 0 | 503 / 0 | Rejected |
| Current CA and both histories restored | 2 / 3 | Ready | 401 / 0 | 200 / 1 | Control passed |

The first two offline reads failed. A fresh CP still issued admission from the stale local Store. The third case demonstrates that the immutable credential/plugin ledger cannot restore managed caller deletions. Recovery needs an independently trusted startup fence covering both histories. None was added here.

In the last three rows the fixture separately replays the original conditional CallerKey delete through the authority, then reopens the Store and compares the snapshots. This requires the original command and revision retained by the test. No automatic caller history replay is established. The stale-root DP contacts the CP directly. For the wrong ACK the mTLS relay changes only the Applied session and observes the CP's `stale_session` NACK. All inference requests go directly to a real DP. The positive control verifies the session-bound proof at 2 and refresh minima 0 then 2. This does not cover a mutually trusted obsolete PKI, sustained isolation or production traffic.
