# redis-rate-limit (external RequestAdmit)

An independent Go module implementing the external `L1.RequestAdmit` stage over
the public `inferbraid.plugin.v1` Protobuf contract on a Unix socket. It gates
requests by RPM and concurrency per (namespace, trusted subject) and manages
request-scoped leases. Core never links a Redis client: the only connection
lives in this plugin process.

## Contract decisions

- **Scope** uses a digest of the namespace, authentication domain and trusted
  subject. The v1 AdmitRequest has no namespace field. Deploy one instance
  per namespace and policy. The mount config must match the process limits
  and namespace exactly. The host supplies the compiled namespace as
  `inferbraid-mount-namespace` gRPC metadata on ValidateConfig. Upgrade hosts
  before deploying this plugin. Missing or conflicting metadata fails warmup.
  The maximum lease TTL is one day. Configure the Redis address only on the process.
- **RPM** counts successful new admissions in a fixed one-minute window
  beginning at the first admission. Rejection, renewal and active replay do
  not increment the counter. Release does not refund it.
- **Concurrency** uses an atomic Redis Lua transition, server time and one
  expiry per lease. Renewal extends the active member and request mapping.
  Release and finish compare lease identity, so an old cleanup cannot remove
  a replacement. A retry with the same subject and request key returns the
  same live lease. After expiry or release, the key can start a new admission.
- **Availability** requires Redis EVAL access when Redis is configured.
  A command uses a dedicated connection with a two-second upper bound.
  A lost response is not replayed automatically. An unclaimed slot expires.
  The memory mode is process-local, for small demos only.
- **Upgrade** uses a new key format. Drain old clients and wait for their
  quota windows and leases to expire before switching. Old and new counters
  cannot enforce a joint limit. The example assumes a trusted local Redis
  network and does not provide TLS, authentication or cluster failover.
- **Read-only modes** (`shadow` / `explain`) do not consume quota.
- **TPM** is intentionally not in v1: the admission view does not carry a
  reserved/estimated token contract, so charging by tokens is deferred until
  that contract is defined. This example only does RPM + concurrency.
- Rejection returns `NoCapacity`, which the gateway maps to HTTP 429 with zero
  upstream calls. A required plugin that is missing or fails preparation is
  fail-closed (503).

## Migration

This version replaces the old `*/rpm` and `*/concurrent` Redis counters with
`inferbraid:quota:{<sha256(namespace, authDomain, subject)>}:{active,rpm,policy,<sha256(idempotencyKey)>}`.
For upgrade and rollback, stop new admissions, keep outgoing processes
renewing and cleaning up until verified drain, then wait for all residual leases
and the last RPM window to expire before switching and reopening admission.
A disconnect does not prove drain. Never flush counters or mix formats.
The policy key binds RPM and concurrency until both the active set and RPM
window expire. Conflicting limits fail closed. Earlier binaries ignore it,
so keep identical limits and TTL throughout a same-format rolling upgrade.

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
the ModelRoute's `requestAdmitPipeline` with matching config (for example
`{"namespace":"default","maxRpm":60,"maxConcurrent":1}` for the Redis command),
publish a release, and send traffic.
With `maxConcurrent: 1`, hold one SSE stream open: a second concurrent request
is rejected (429) and the upstream is not called; cancel the first stream and
a following request succeeds.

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
