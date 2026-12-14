# Inference gateway iteration plan

English | [简体中文](iterations.zh-CN.md)

Applications should reach multiple inference services through stable model names. Operators should be able to release and roll back policy plugins independently. The proposed sequence describes dependencies without committing to dates or versions. See the [feature matrix](features.md) for current support.

**The next cycle covers I0 and I1 only.** Demonstrate installation, mounting, release, inference, upgrade and rollback in Linux merged mode with two local mock backends and independent plugin processes over local gRPC Unix sockets. Qualify split deployments separately. Defer additional runtimes, a marketplace, more databases and a broad console redesign.

## I0 · Make routing decisions reproducible

Start each fix with a permanent regression test. A temporary test reproduced D1 during review. Confirm the remaining findings with dedicated cases.

| ID | Change | Acceptance case |
| --- | --- | --- |
| D1 · P1 | Make [built-in Pick](../internal/plugins/builtin/l2/pick/pick.go) read-only for Explain and Shadow. Preserve live penalties and cleanup | In highest mode with A/B scored 1/0.98 and penalty 0.05, 100 identical explanations select A without changing in-flight counts. Concurrent live requests still incur penalties. Success, cancellation and failure restore the baseline |
| D2 · P1 | Resolve entry, implicit model and route by exact namespace in the [Explain handler](../internal/app/explain.go). Use the same namespace for pools and stages in [diagnostics](../internal/dataplane/pipeline/diagnostics.go) | Use identical entry, route and pool names with different replicas in default and team-a. Test explicit and implicit models. Return a missing-resource error when the requested namespace has no match |
| D3 · P1 | After D1 and D2, share candidate filtering, score aggregation and result validation between the [live kernel](../internal/dataplane/pipeline/kernel.go) and diagnostics. Use mode to control execution | Fix the snapshot, input and seed. Compare supported built-in stages. Empty required scores fail and empty optional scores skip in both paths. Mark unavailable external stages unsupported and label partial results. Diagnostics make zero external RPCs, issue zero leases and send zero upstream calls |
| D4 · P2 | Align weight limits in the [compiler](../internal/control/compiler/compiler.go) and [weighted selector](../internal/plugins/builtin/l1/weighted/weighted.go). Widen both accumulation and sampling. Document distribution changes from hashing | Cover negatives, all-zero sets, zero-weight standby pools and valid int32 weights totaling 2³² and 2³²+1. Verify no panic or truncation and exercise every positive pool with fixed samples |
| D5 · P2 | Split [gRPC peer identity](../internal/plugins/runtime/grpc/identity.go) by platform. Preserve Linux checks and reject affected mounts where equivalent support is unavailable | Compile Core and run portable tests on macOS. Run socket contract tests on Linux, which remains the release target |

## I1 · Deliver third-party plugins independently

Integrate with the gateway after D1–D3. W1 and W2 can proceed in parallel after W0. W3 provides tooling throughout and the final demonstration.

### W0 · Define host contracts

- Map [Protobuf](../api/plugin/v1/plugin.proto), the [Go SPI](../sdk/go/plugin/) and [live stages](../internal/plugins/capabilities/external.go) to mount locations, allowed inputs, permissions, timeouts, failure policies and versions. Preserve the five routing stages. Observer and RequestAdmit RPCs remain reserved today.
- Align the compiler, Prepare, runtime and Admin forms. Grant access per mount. Reject unknown required capabilities or incompatible versions during preparation while the previous revision serves. Verify isolated configs for two mounts of one version.
- Enable each stage independently once contracts, host support, examples and negative tests pass. Then update support claims. Reserve removed Protobuf numbers and names.

### W1 · External Observer and usage-exporter

- Follow [built-in observer](../internal/plugins/builtin/observer/) semantics. Emit one terminal event per logical request and identify attempts separately. Bound event size, queue depth, batch size, timeout and shutdown wait. Isolate queues per mount and count overflow drops.
- Version the ConsumeEvents fields. Include request ID, revision, model, pool, replica, outcome, duration, time to first token when applicable and upstream-reported usage. Test missing, partial, zero and inapplicable values. Exclude raw bodies, credentials and arbitrary attrs. Require a separate grant for redacted caller IDs.
- Require nonnegative EventAck counts that sum to the batch size. Distinguish local drops, consumer drops, timeouts and invalid acknowledgments. Initially avoid replay on uncertain acknowledgment. Delivery is best effort. Pricing and billing stay downstream.
- Cover JSON, SSE, cancellation, upstream failure and cross-pool failover. Block one consumer until overflow. Verify that another keeps working, queues remain bounded, inference completes independently of acknowledgments and no inference is duplicated.

### W2 · External RequestAdmit and redis-rate-limit

- Start with RPM and concurrency limits scoped by namespace and trusted subject. Only the separate plugin connects to test Redis. Defer TPM until the contract defines estimate inputs, reservations and reconciliation with actual usage.
- Invoke once per logical request per mount after authentication and authorization and before pool selection. Keep idempotency keys stable across attempts. Separate request, pool and endpoint leases. Return 429 on quota rejection and 503 on required plugin unavailability. Assert zero upstream calls for both.
- Define expiry, renewal failure, idempotent release and recovery after uncertain timeouts. Keep the old instance responsible for renewal and release across long-stream upgrades. Return concurrency slots on cancellation, disconnect and completion without refunding RPM.
- With concurrency limited to one, hold the first SSE stream, reject the second and accept a third after cancellation. Verify one admission across safe pre-send failover. Never replay inference after uncertain send or downstream commitment.

### W3 · Developer tools and demonstration

Add both [examples](../examples/plugins/) as independent Go modules using only public contracts. Start with scripts and use feedback to prioritize the proposed CLI below.

| Command | Acceptance |
| --- | --- |
| `inferbraid plugin init` | Generate a buildable minimal plugin, sample config and contract tests |
| `inferbraid plugin validate` / `test` | Exercise Describe, ValidateConfig, deadlines, cancellation and invalid output. Exit nonzero on failure |
| `inferbraid plugin inspect` / `list` | Distinguish installed, declared, mounted and active versions. Report stages and redacted errors |

Follow the [plugin guide](plugins.md) to install and release v1. Hold a stream open, upgrade to v2, send a new request, finish the old stream and roll back as a new revision. Capture plugin versions, leases and event counts per request. Failed preparation must leave traffic unchanged and rollback must preserve revocations. No gateway rebuild is required.

## Later milestones

| Sequence | Dependencies and scope | Exit evidence |
| --- | --- | --- |
| I2 · Protocols | After I1, qualify [existing adapters](../internal/plugins/builtin/protocol/) individually. Start with Embeddings and Anthropic Messages, then stateless Responses, Rerank and Gemini. Evaluate images, audio and stateful sessions later | Document ingress, upstream, conversion, streaming and capability limits per operation. Test vector ordering, tools, structured output, stream termination, cancellation and usage. Reject lossy conversions before upstream calls. Regress Chat JSON/SSE |
| I3 · Scheduling | After I1, run alongside I2. Connect real vLLM and SGLang [signals](../internal/dataplane/signals/). Open scoped L1 Select for cost, latency and capacity policies. Evaluate L2 queue, GPU, KV, prefix and session affinity in sequence | Compare to weighted routing. Exercise missing or stale signals and replica generation changes. Require typed, authorized, bounded, namespace-scoped cache hints. Qualify disaggregated prefill/decode executors, cancellation and cleanup separately |
| I4 · Governance and operations | Reuse I1 contracts for external authentication, authorization and request/response transforms. Then evaluate distributed quotas, tracing, health, circuit breaking and split diagnostics | Reject requests on required policy failure. Recheck targets, capabilities and buffer limits after transforms. Show active versions, stage duration, rejection and drop reasons in the console. Qualify Operator, Gateway API and EPP independently |

## Acceptance for every cycle

- Record revision, topology, redacted config, reproduction commands, expected and observed outcomes, failures and skips per work package. Run `make check` for Go changes, `make test-e2e` for gateway behavior, `make race` for concurrency, lifecycle or cancellation, `make check-api` and `make test-contract` for contracts, and `make test-dashboard` for console changes.
- Exercise real releases against local mock models and capture responses and upstream counts. Run `make test-integration-pg` for split deployments and `make test-upgrade-required` for upgrade recovery. Demo mode cannot validate these paths.
- For I3, follow the [performance guide](../tests/perf/README.md). Fix hardware, engine version, model, input/output length distributions, concurrency and warmup. Set thresholds before testing. Report P50/P95/P99 TTFT and TPOT, throughput, success rate, GPU utilization and cache hit rate. Record mock results, real-engine results and [production acceptance](features.md#production-acceptance) separately.
