# I4 governance and operations evaluation

English | [简体中文](governance-evaluation.zh-CN.md)

## Evidence and current decisions

The [delivery plan](iterations.md) calls for evaluation before expanding privileges. The table distinguishes existing controls from work that still needs evidence. No new external credentials or transform permissions are granted here.

| Area | Current control | Decision and acceptance gate |
| --- | --- | --- |
| Authentication | The host authenticates before admission. Live gRPC receives no inbound bearer token. | Keep external authentication disabled. Require a purpose-specific credential projection, revocation tests, bounded deadlines and zero sends on timeout or invalid identity before enabling it. |
| Authorization | Namespace, model, operation and candidate checks stay in the host. | Keep the host authoritative. A future policy may only narrow the set. Test forged identities, empty allowed sets, cross-namespace targets and unavailable policy with zero sends. |
| Request and response transforms | No general external transform on this path. | Defer until the host rechecks the operation, target, capabilities and credentials after changes, enforces body and frame limits, and tests cancellation and no replay after commitment. |
| Distributed quotas | RequestAdmit supports request leases. The Redis example is plugin-owned. | Require two gateway instances sharing Redis, one permit, cancellation, release after renewal, lost acknowledgements and store outage tests. The mock lease demo does not certify Redis or token settlement. |
| Tracing | Bounded asynchronous observer events and terminal request logs are available. | Keep trace export optional. Test redaction, sampling, queue exhaustion and shutdown against an isolated collector before claiming distributed tracing. |
| Health and circuit breaking | Endpoint eligibility and plugin call governance are separate controls. | Do not equate plugin timeout with endpoint failure. Test generation changes, probe recovery and a no-eligible-target response before enabling automated endpoint ejection. |
| Split diagnostics | Each DP owns its runtime and process counters. | Compare the desired revision with admitted and applied state for each live session. A disconnected member does not prove isolation. A shared timeline with per-stage timings and version history remains unverified. |

## Diagnose delivery loss

Start with the request log status and bounded failure kind. Compare the release view with each DP and scrape the DP metrics endpoint when enabled. Use counter deltas within the same process lifetime. Do not add counters with different units.

| Counter suffix after `inferbraid_observer_` | Meaning |
| --- | --- |
| `host_dropped_total` | Event deliveries discarded before the observer call |
| `plugin_dropped_total` | Events reported dropped by a valid acknowledgement |
| `invalid_ack_total` | Batches with invalid counts, including errors rejected by the gRPC carrier |
| `timeout_total` | Batches ending with a deadline or plugin timeout |
| `delivery_error_total` | Other failed batches with uncertain delivery |

An unknown acknowledgement never triggers inference replay. These process-wide counters have no caller, request or payload labels. They cannot establish billing completeness or identify an individual mount.

Run `go test ./internal/dataplane/httpserver ./internal/plugins/builtin/observer/prometheus -run TestObserver` and `cd dashboard && npm test -- TelemetryPages.test.tsx`. These tests inject failures and use dashboard fixtures. They do not qualify a production deployment, Operator, Gateway API or EPP.

## Distributed quota experiment

The [Redis plugin test](../examples/plugins/redis-rate-limit/lease_process_test.go) ran on macOS against local Redis 8.4.0. Two independent plugin processes shared one permit over gRPC Unix sockets. A TCP proxy discarded a committed Redis reply. Explicit replay recovered the same lease. Cancellation reclaimed the slot without refunding RPM. Further tests checked one winner out of 16 concurrent callers, renewal beyond the original deadline, expiry, stale release and store outage. Run `go test -race -count=1 -v ./...` in the example module with Redis installed.

Use one process policy per namespace. The new atomic key format does not share counters with the old demo. Drain the old version and allow quota windows and leases to expire before switching. The [Linux fixture](../examples/plugins/redis-rate-limit/test-gateways.sh) also passed with two merged gateway instances in one test process, two standalone plugins and Redis. A stream held beyond 2.6 seconds blocked the other gateway (429). Cancellation restored capacity (200). Redis outage returned 503. The mock model received exactly two requests. Separate gateway hosts, Redis failover and production traffic remain unverified.
