# B2.2 · Unexpected DP exit

[简体中文](dp-crash.zh-CN.md)

From the repository root, with both trusted local commits, cached Go dependencies and a local Docker daemon with `postgres:16`, run only `TestDPCrash`:

```sh
tests/upgrade/recovery-admission.sh --dp-crash b0fc48628f5479038b191cf6e1cdd1382fde1685 a66d3932cf3dc9975d533d1030f3d652bba22c5e
```

The script overlays B1 and B2 locally and adds the working tree drivers. It starts a disposable PostgreSQL container, a split CP and two DP children with temporary identities on loopback. Unlike the graceful stop in `split_deployment_test.go`, this drill verifies SIGKILL of one child while a mock SSE response is open on the survivor.

Observed on PostgreSQL 16.16 with two DPs admitted at the same revision and watermark zero. Times are sample checkpoints from kill initiation.

| Checkpoint | Observation | Additional upstream calls |
| --- | --- | ---: |
| Before exit | Victim preflight and survivor stream content | 2 |
| +2 ms | Victim connection refused, survivor short request HTTP 200 | 0 + 1 |
| +54 ms | After an unrelated revocation, hold the replacement's first refresh. Session 2 → 3, admission revision cleared, readiness and inference 503. Original admission replay through the same CP-facing certificate returned 409 `stale_or_replayed_connection`. | 0 |
| +1081 ms | Matching revision, plan digest and session grant at watermark 1, DP refresh minimum 0 → 1, replacement HTTP 200 | 1 |
| +1081 ms | Release final frame. Original stream completed with one content marker, one DONE and no replay. | 0 |

Four upstream calls total. Only the control exchange was paused. Clients targeted each DP directly. The drill measures neither production ingress failover nor N−1 capacity or performance. It makes no continuity claim for requests on the killed process.

- Overlay tree `065787610ec47ed4d1392fa339998ebe4a537f9b`
- Test tree `cd8d614c00115321ae9e1340103d1c2a119fd855`
- Test binary SHA-256 `94df7cbb0fcaa47c77716590ca7d7d6406ab70ae1abe336773061d21cf265a10`
