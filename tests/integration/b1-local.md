# Local B1 split gateway checks

[简体中文](b1-local.zh-CN.md)

Stacked on #53 at `e663c5530a9b69f5a428eeedf99065beaa1eeca4`. Run from the repository root with a local Docker socket, cached Go dependencies and local images `postgres:16` and `redis:8.4-alpine`.

```sh
bash tests/integration/b1-local.sh
bash tests/integration/b1-local.sh online
```

The runner builds CP and both DPs from one checkout, two external Score versions outside it, and the Redis probe with a temporary 5 s TTL and 100 RPM overlay. Each DP has independent sockets. The containers share loopback only. Each run owns its database and each case gets a fresh schema and Redis process. No host DSN is consumed.

- `continuous` holds one managed K1 SSE on A across failed prepare, recovery to B and both sync cuts. Static K2 checks each DP. A local HTTP/2 proxy checks old and new connections alongside direct HTTP. The original stream must finish once. Delete K1, replace DP2, replay a stale Prepared ACK using observed Hello capabilities, recover sequentially and publish a new static A revision.
- `forced` keeps the final frame blocked until cancellation. `online` drops only DP1 revocation messages while CallerKey updates and exchanges continue. Both check the original backend stop, lease journal and Redis Lua removal. The online case brackets PostgreSQL commit between DELETE start and 204, verifies the row and generation independently, and bounds elapsed time to mock exit on one monotonic clock.
- `history` and `history-delete` check six selections fail preview with 403 and no submission, then restore the five committed selections with a fresh preview and verify traffic on both DPs.

Baseline sample from the five-case run took 26.12 s. K1 had one normal DONE, two independent cancellation cases and one release callback and removal per tracked lease. Online commit to mock exit was 4.765627919–4.768932961 s over 202 successful exchanges. Retain verbose output for per-request evidence.

This is local development evidence. It excludes real L7 isolation, drain attestation, production identity and authorization, exact commit and host cancellation timestamps, clock skew and cancellation budgets, arbitrary queued or unknown sends, observer retirement, Score runtime faults, Redis outages, CP failover and load. The 5 s probe uses the DELETE response as a scheduling bound. The stop assertion uses DELETE start. No production R1 sign-off follows.
