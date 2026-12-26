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

**Keep the offline copy isolated.** Ledger equality alone cannot authorize traffic. The following drill separately exercises admission.

## B1.R4 admission after restore

**Six cases passed in one local run** with Go 1.26.12 darwin/arm64 and PostgreSQL 16.16. Run from the repository root with both trusted commits, cached Go dependencies and a local postgres:16 image. Use the updated drivers in this checkout. The script builds the merged tree plus those two integration test files using a temporary index. It starts a disposable loopback container, restores a separate database per case and runs only TestRecoveryAdmission. The log digest identifies this run, including timings.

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

Managed K1 and static K2 initially returned 200 with one mock call each. The dump predates K1 deletion and a separate credential revocation. The stopped source reached revocation watermark 2 and CallerKey generation 3. Each copy started at 1 and 2. The source supplied the independent checkpoint and one-shot Unix witness. The missing-ledger case closed the source handle used by the witness. The missing-checkpoint case omitted recovery configuration. The ledger-only case left CallerKey state stale. The final three cases used both offline restore operations, then reopened the copy and checked both histories. The fixture never reissued the deletion against a copy.

Control health and authenticated Admin reads returned 200 in every case. The write probe retried the second revocation. The CP column gives Admin readiness / write / control exchange. Key columns give inference HTTP status / additional mock calls.

| Case | Watermark / key generation | CP | DP state / readiness | K1 | K2 |
| --- | --- | --- | --- | --- | --- |
| Ledger unavailable | 1 / 2 | 503 / 503 / 503 | No session / 503 | 503 / 0 | 503 / 0 |
| Checkpoint absent | 1 / 2 | 503 / 503 / 503 | No session / 503 | 503 / 0 | 503 / 0 |
| Ledger only | 2 / 2 | 503 / 503 / 503 | No session / 503 | 503 / 0 | 503 / 0 |
| Peers trust the old CA | 2 / 3 | 503 / 503 / 503 | No session / 503 | 503 / 0 | 503 / 0 |
| Wrong Applied session | 2 / 3 | 200 / 202 / 200 | Pending / 503 | 503 / 0 | 503 / 0 |
| Fully caught up | 2 / 3 | 200 / 202 / 200 | Ready / 200 | 401 / 0 | 200 / 1 |

Both peers in the old-root case could complete mTLS under the obsolete CA. The checkpoint pinned the current root. The relay observed actual CP responses and altered only the Applied session in the wrong-ACK case. The CP returned `stale_session` and session 3 had no admission. Inference went directly to the DP. The successful case matched session 1 and admission generation 1 to the proof at watermark 2. DP refresh minima advanced from 0 to 2. No gate or key generation regressed.

The earlier 9f11ef7c / 35c8c704 experiment admitted deleted K1 in the first three cases. This passing result depends on the new B1 runtime and its CallerKey recovery support. It covers one provable deletion with a frozen source and a five-minute checkpoint. Arbitrary key histories, production RPO, prolonged isolation and live cutover remain unverified.
