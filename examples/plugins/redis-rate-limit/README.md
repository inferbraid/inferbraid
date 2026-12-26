# redis-rate-limit (external RequestAdmit)

An independent Go module implementing the external `L1.RequestAdmit` stage over
the public `inferbraid.plugin.v1` Protobuf contract on a Unix socket. It gates
requests by RPM and concurrency per (namespace, trusted subject) and manages
request-scoped leases. Core never links a Redis client: the only connection
lives in this plugin process.

## Contract decisions

- **One process policy**: `namespace`, `maxRpm`, `maxConcurrent`, and
  `leaseTtlMs` are fixed at process start (`--redis` is process-only). Each
  mount's `config` must be non-empty and match those values exactly;
  `ValidateConfig` rejects empty or mismatched mounts (for example a process
  with `maxConcurrent: 4` and a mount with `maxConcurrent: 1`) so admission can
  never apply a different quota than the one validated. The default quota
  namespace is `default`; it is configured explicitly for other namespaces.
  Use a separate process/socket per policy and namespace. Keep all replicas
  on the same limits. The default TTL is 90000 ms (range 1–86400000 ms).
  Gateways and Redis need synchronized clocks for absolute expiration times.
- **Keys** hash `(namespace, authDomain, subject)` into one isolated subject
  window; the subject comes from the host-trusted identity.
- **RPM** uses a one-minute counter in Redis (or in-process memory when
  `--redis` is empty, for tests/single-process demos).
- **Concurrency** is tracked by active lease identity in one atomic store
  transition (a Lua script on Redis, a mutex on memory). `RenewLease` extends
  expiry only when the lease ID still owns the active slot; expired or replaced
  leases cannot be revived. `ReleaseLease` / `OnFinish` reclaim the slot
  atomically and idempotently by lease ID, so a duplicate or delayed release
  never frees a successor lease. An RPM quota is never refunded when a request
  ends.
- **Idempotency**: the host's idempotency key is stable across failover
  attempts. Re-admitting the same key recovers the active lease ID from the
  shared store without consuming another slot, so an admitted request is never
  charged twice and its release cannot decrement another request's slot.
  Replays and renewals never shorten an active lease's expiry, and the owner
  key's TTL is synchronized with that expiry across instances.
  The host supplies the compiled namespace as
  `inferbraid-mount-namespace` gRPC metadata on ValidateConfig. Upgrade hosts
  before deploying this plugin. Missing or conflicting metadata fails warmup.
- **Availability** requires Redis EVAL access when Redis is configured.
  A command uses a dedicated connection with a two-second upper bound.
  A lost response is not replayed automatically. An unclaimed slot expires.
  The memory mode is process-local, for small demos only.
- **Read-only modes** (`shadow` / `explain`) do not consume quota.
- **TPM** is intentionally not in v1: the admission view does not carry a
  reserved/estimated token contract, so charging by tokens is deferred until
  that contract is defined. This example only does RPM + concurrency.
- Rejection returns `NoCapacity`, which the gateway maps to HTTP 429 with zero
  upstream calls. A required plugin that is missing or fails preparation is
  fail-closed (503).

## Migration

This version replaces the old `<namespace>/<authDomain>/<subject>/rpm` and
`.../concurrent` counters with four key types per subject window:

- `inferbraid:quota:{<sha256(namespace,authDomain,subject)>}:active` — ZSET of
  active lease IDs scored by expiry in Unix milliseconds;
- `...:policy` binds the shared limits;
- `...:rpm` — one-minute counter;
- `...:<sha256(idempotencyKey)>` — owner key holding the active lease ID with
  `PX` synchronized to that lease's effective expiry (bare hex hash suffix, no
  `owner:` prefix).

The two formats are not interoperable and **old and new processes must never
run against the same Redis at the same time** (they would count quota and
release leases in separate keyspaces). Redis must allow `TIME` inside `EVAL`.

Upgrade (old -> new) and rollback (new -> old) are symmetric:

1. Stop traffic for the release group and drain all in-flight requests.
   Keep outgoing processes renewing and cleaning up until verified drain.
   A disconnect does not prove drain.
2. Wait until every old/new lease has expired (longer of the configured lease
   TTLs, default 90s) and the previous RPM window has elapsed (60s from the
   last admission; releases do not refund RPM). Confirm the old keyspace is
   empty before switching.
3. Switch **all** plugin processes to the target version together.

Deleting or flushing keys is **not** a substitute for draining: it drops
active-lease records while requests are still in flight and can re-grant RPM
quota, so both directions can double-admit or double-charge across the switch.

The policy key binds RPM and concurrency until both the active set and RPM
window expire. Conflicting limits fail closed. Earlier binaries ignore it,
so keep identical limits and TTL throughout a same-format rolling upgrade.

### B2.2 drain drill

[简体中文](migration.zh-CN.md)

From this module, with local `redis-server` and `redis-cli` on PATH, run

```bash
INFERBRAID_TEST_REDIS_MIGRATION=1 go test -run '^TestRedisMigrationWindow$' -count=1 -timeout=120s -v .
```

The test launches a disposable Redis and two sequential processes of the
same build. After two admissions three seconds apart, the outgoing process
renews and releases one lease. The other expires naturally. RPM stays at 2.
Redis starts its fixed window on the first admission, so even an empty
keyspace can be too early. The driver waits at least 60 seconds from the
last response and checks all keys are gone before starting the successor.
It verifies four outgoing and two incoming Redis EVAL calls. On Redis 8.4.0
the keyspace was empty at +57.54 s. Cutover occurred at +60.14 s. The new
request finished with zero active leases and RPM 1.

Stopping admissions and delaying cutover are operator actions modeled by the
driver. The test covers neither legacy binaries nor ingress drain. Never mix
incompatible key formats or clear keys to accelerate migration.

## Build and test

```bash
cd examples/plugins/redis-rate-limit
go test -race -count=1 -v ./...
```

When `redis-server` is on PATH the tests start disposable loopback instances
without persistence. Two plugin processes exercise replay, cancellation and
capacity over independent UDS connections. Additional tests cover contention,
expiry, stale release and store failure. Missing Redis skips those tests.

## Run with the gateway

From the repository root, run `bash examples/plugins/redis-rate-limit/run.sh`.
This builds the combined gateway test binary once and exercises the real
plugin processes with in-memory stores. It uses Linux directly or a
network-isolated Linux container on other hosts. The mock upstream blocks
the final SSE frame until cancellation; assertions cover 429 with no added
inference, upgrade, and rollback as a new revision.

For a standalone plugin process, run the following in this module:

```bash
# With a real Redis (counter store shared across plugin instances):
runtime="$(mktemp -d /tmp/ib-plugin.XXXXXX)"
go build -o "${runtime}/redis-rate-limit" .
"${runtime}/redis-rate-limit" --socket "${runtime}/plugin.sock" \
  --redis 127.0.0.1:6379 --max-rpm 60 --max-concurrent 1

# Or with in-process memory (single process / demo):
"${runtime}/redis-rate-limit" --socket "${runtime}/plugin.sock" \
  --max-rpm 60 --max-concurrent 2
```

Declare an `l1@grpc` PluginVersion with stages `["RequestAdmit"]`, mount it on
the ModelRoute's `requestAdmitPipeline` with a matching `config` (for the
example above, `{"namespace":"default","maxRpm":60,"maxConcurrent":1}`),
publish a release, and send traffic.
With `maxConcurrent: 1`, hold one SSE stream open: a second concurrent request
is rejected (429) and the upstream is not called; cancel the first stream and
a following request succeeds.

Use a fresh, owner-only runtime directory for each process. Supply its
absolute socket path to both the plugin and the gateway catalog. Binding
fails if the path already exists, including a stale socket. The plugin never
unlinks the path, even on graceful shutdown. The launcher should retire its
private directory only after all users have stopped. Never reuse a live path.

## Two-gateway integration test

Run `./test-gateways.sh` with Go and Docker on an amd64 or arm64 host.
It builds the test and plugin binaries for Linux, then runs two combined
gateway instances in the test process with separate plugin processes, one
local Redis server and a mock model in a network-isolated container.
The first SSE request holds the permit beyond the initial lease. The other
gateway returns 429, then succeeds after cancellation. Redis outage returns
503. Only the stream and the post-cancellation request reach the model.

The fixture registers v1 and v2 separately. By default both use the current
build. Set `IB_PREVIOUS_RRL` to the absolute path of a compatible previous
Linux binary for the first gateway to exercise a real rolling upgrade.

The same script also runs a separate single-gateway regression with fresh
temporary SQLite storage and a dedicated, non-persistent Redis instance.
Two synthetic subjects hold distinct one-slot buckets. An SSE request
stays on mock A while an Admin release changes the route to mock B.
The test reads both live lease IDs and scores, waits for renewals before
and after the change, and reads the original stream through DONE and EOF.

A test-only gRPC server wraps the example limiter and Redis backend. It
records lease callbacks and connection closure. The old connection must
remain open through cleanup and close while the new connection stays open.
This is external lifecycle evidence. Internal reference counts are not
exposed. Both ReleaseLease and OnFinish call the release script. The test
counts the guarded Lua ZREM for each exact bucket and member via MONITOR
on this disposable server only. Expiry alone cannot satisfy the check.
