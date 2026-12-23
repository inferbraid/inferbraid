# redis-rate-limit (external RequestAdmit)

An independent Go module implementing the external `L1.RequestAdmit` stage over
the public `inferbraid.plugin.v1` Protobuf contract on a Unix socket. It gates
requests by RPM and concurrency per (namespace, trusted subject) and manages
request-scoped leases. Core never links a Redis client: the only connection
lives in this plugin process.

## Contract decisions

- **Keys** are `namespace/authDomain/subject`. The namespace comes from the
  plugin's per-mount config (`namespace`), so one plugin version can serve
  several isolated mounts; the subject comes from the host-trusted identity.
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
- **Read-only modes** (`shadow` / `explain`) do not consume quota.
- **TPM** is intentionally not in v1: the admission view does not carry a
  reserved/estimated token contract, so charging by tokens is deferred until
  that contract is defined. This example only does RPM + concurrency.
- Rejection returns `NoCapacity`, which the gateway maps to HTTP 429 with zero
  upstream calls. A required plugin that is missing or fails preparation is
  fail-closed (503).

## Migration

This version replaces the old `*/rpm` and `*/concurrent` Redis counters with
`inferbraid:quota:{<sha256(namespace, authDomain, subject)>}:{active,rpm,owner:*}`.
The formats are not interoperable: roll out all plugin processes together
after draining in-flight requests (or flush the old keys), and run against a
Redis that allows `TIME` inside `EVAL`. Mixed old/new processes would count
quota twice.

## Build and test

```bash
cd examples/plugins/redis-rate-limit
go test -race ./...
```

Tests cover both the memory backend and an isolated local `redis-server`
(skipped when `redis-server` is not on `PATH`); a two-process test exercises
two real plugin binaries over one Redis instance.

## Run with the gateway

```bash
# With a real Redis (counter store shared across plugin instances):
go build -o /tmp/redis-rate-limit .
/tmp/redis-rate-limit --socket /tmp/redis-rate-limit.sock \
  --redis 127.0.0.1:6379 --max-rpm 60 --max-concurrent 1

# Or with in-process memory (single process / demo):
/tmp/redis-rate-limit --socket /tmp/redis-rate-limit.sock \
  --max-rpm 60 --max-concurrent 2
```

Declare an `l1@grpc` PluginVersion with stages `["RequestAdmit"]`, mount it on
the ModelRoute's `requestAdmitPipeline`, publish a release, and send traffic.
With `maxConcurrent: 1`, hold one SSE stream open: a second concurrent request
is rejected (429) and the upstream is not called; cancel the first stream and
a following request succeeds.
