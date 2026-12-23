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
- **Read-only modes** (`shadow` / `explain`) do not consume quota.
- **TPM** is intentionally not in v1: the admission view does not carry a
  reserved/estimated token contract, so charging by tokens is deferred until
  that contract is defined. This example only does RPM + concurrency.
- Rejection returns `NoCapacity`, which the gateway maps to HTTP 429 with zero
  upstream calls. A required plugin that is missing or fails preparation is
  fail-closed (503).

## Migration

This version replaces the old `<namespace>/<authDomain>/<subject>/rpm` and
`.../concurrent` counters with three keys per subject window:

- `inferbraid:quota:{<sha256(namespace,authDomain,subject)>}:active` — ZSET of
  active lease IDs scored by expiry in Unix milliseconds;
- `...:rpm` — one-minute counter;
- `...:<sha256(idempotencyKey)>` — owner key holding the active lease ID with
  `PX` synchronized to that lease's effective expiry (bare hex hash suffix, no
  `owner:` prefix).

The two formats are not interoperable and **old and new processes must never
run against the same Redis at the same time** (they would count quota and
release leases in separate keyspaces). Redis must allow `TIME` inside `EVAL`.

Upgrade (old -> new) and rollback (new -> old) are symmetric:

1. Stop traffic for the release group and drain all in-flight requests.
2. Wait until every old/new lease has expired (longer of the configured lease
   TTLs, default 90s) and the previous RPM window has elapsed (60s from the
   last admission; releases do not refund RPM). Confirm the old keyspace is
   empty before switching.
3. Switch **all** plugin processes to the target version together.

Deleting or flushing keys is **not** a substitute for draining: it drops
active-lease records while requests are still in flight and can re-grant RPM
quota, so both directions can double-admit or double-charge across the switch.

## Build and test

```bash
cd examples/plugins/redis-rate-limit
go test -race ./...
```

Tests cover both the memory backend and an isolated local `redis-server`
(skipped when `redis-server` is not on `PATH`); a two-process test exercises
two real plugin binaries over one Redis instance.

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
