# Features and roadmap

English | [简体中文](features.zh-CN.md)

[Offline Core candidate support and lifecycle](core-candidate.md)

This page lists what users can deploy today and the major areas under
development. **Implemented** is scoped to the uses described. **Experimental**
means some pieces exist but aren't supported in the Core release path.
**Planned** indicates direction, not a release date.

[Scoped Admin evidence and plugin impact](admin-evidence.md)

[Governance evaluation and delivery counters](governance-evaluation.md)

## Available today

| Feature | Status | What you can do |
| --- | --- | --- |
| AI inference gateway | Implemented | Expose stable model names via OpenAI-compatible Chat (JSON and streaming SSE) and model listing, while changing the model names or providers behind them. |
| OpenAI Embeddings | Mock-tested | POST `/v1/embeddings`, `openai.embeddings`, `openai-embeddings@builtin` on entry and pool. Same protocol only. One text or a text batch, JSON float vectors, no streaming, 4 MiB upstream success limit. Restores input order and public model. No token arrays or base64. [Gateway test](../tests/e2e/full/embeddings_test.go). |
| Anthropic Messages | Mock-tested | POST `/v1/messages`, operation `anthropic.messages`, `anthropic-messages@builtin` on entry and pool. Native JSON/SSE only, including native response model IDs. Use gateway bearer auth and `Anthropic-Version: 2023-06-01`. Declare `streaming`, `tools`, `tool_stream` and `structured_output` as applicable. No beta headers, Chat conversion or multiple outputs. [Gateway test](../tests/e2e/full/messages_test.go). |
| Gemini text | Mock-tested | Native [generateContent](https://ai.google.dev/api/generate-content) and `streamGenerateContent?alt=sse` under `/v1beta/models/{model}:`. Both sides use `gemini@builtin` with operation `gemini.generateContent`. Inline text only. Upstream model replaces the path segment. No key query, media, tools or cached context. Use compatible servers with host-managed authentication. [Test](../tests/e2e/full/gemini_test.go). |
| Rerank | Mock-tested | POST `/v1/rerank`, operation `rerank.v1` and `rerank@builtin` at both ends. Text documents, JSON only (4 MiB upstream success limit), exactly `top_n` results (default all). Preserve ranking and original document indexes. Reject duplicates, missing scores or invalid indexes before commitment. Token usage is not applicable. [Test](../tests/e2e/full/rerank_test.go). |
| Stateless Responses | Mock-tested | POST `/v1/responses`, operation `openai.responses`, `openai-responses@builtin` on both sides. Inline text with explicit `store:false`, JSON or SSE. No prior IDs, conversation, background execution or hosted tools. Function tools and structured output require declared capabilities. [Test](../tests/e2e/full/responses_test.go). |
| Two-level model routing | Implemented | Route across service pools, then select replicas within self-hosted pools. Use static or dynamically discovered replicas, or connect to a third-party HTTPS model API. |
| External plugin provenance | Limited | Same-architecture Linux static ELF, independent deployment approvals, signed manifests and pinned connections. Unsigned mode is explicit and for isolated development only. See [migration](plugins.md#deployment-approval-and-migration). |
| Pluggable routing | Implemented | Compose built-in policies or plug in your own pool matching, filtering and selection and replica filtering, scoring, and selection over a local gRPC socket. See the [plugin guide](plugins.md). |
| Access and credentials | Implemented | Scope and rotate caller API keys, manage upstream credentials separately, and revoke an upstream credential or plugin version without restarting the gateway. |
| Engine signals | Mock-tested | On a static self-hosted pool use one default `metricsCollectors` mount, `vllm@builtin` or `sglang@builtin`. Scrapes the endpoint origin at `/metrics` every 5 s, without redirects, up to 4 MiB. Optional `engine-load@builtin` L2 Score accepts `{"metric":"queue"}`, `kv_usage` or `prefix_ratio`. Missing, stale (15 s) or replaced candidates skip the whole score. GPU cache occupancy and aggregate prefix ratio do not establish GPU utilization or a request-specific cache hit. [Mock gateway test](../tests/e2e/full/engine_load_test.go) · [Queue comparison](engine-comparison.md). |
| GPU and session preferences | Mock-tested | `engine-load@builtin` metric `gpu_percent` consumes a single co-located `DCGM_FI_DEV_GPU_UTIL` gauge (0–100). Multiple device series immediately withdraw the last GPU value for that endpoint generation. The whole GPU score abstains until every candidate again has a fresh single series. Optional L2 Score `session-sticky@builtin` requires `{"sessionHeader":"X-InferBraid-Session"}`. Only a digest scoped to namespace, subject and route reaches the scorer. Missing, duplicate, credential, non-printable and oversized (>128 bytes) hints are ignored. Affinity grants no state ownership. Admin Explain has no live session digest and reports `affinity_hint_absent`. Its endpoint may differ from live traffic. |
| External admission and observation plugins | Implemented | Mount third-party gRPC plugins for once-per-request RequestAdmit (RPM/concurrency via a plugin-owned counter store such as Redis; Core has no Redis dependency) and for asynchronous, bounded, best-effort Observer delivery of versioned usage events. Rejection returns 429 with zero upstream calls; missing required plugins fail closed with 503. |
| Configuration and operations | Implemented | Manage configuration and inspect status in the Dashboard. Confirm releases and rollback in the Dashboard, CLI or Admin REST API. Routing Explain is available in merged mode. |
| Availability and lifecycle | Implemented | Publish versioned plans, configure cross-pool failover where retry is safe, and drain instances for replacement. Lossless drain depends on the ingress configuration. |
| Observability and usage | Implemented | Inspect metrics and redacted events, and collect token counts reported by upstreams. Core does not perform billing. |
| Dashboard operations console | Implemented | Use the embedded console's Observe/Gateway/Configure/Operate sections, schema-driven plugin forms, provider presets, upstream probe and model sync, release history and rollback, and revocation management. English/Chinese UI and light/dark/system themes are included. |
| Built-in request telemetry | Implemented (opt-in) | With `--enable-telemetry`, a host-managed `telemetry@builtin` observer writes bounded, redacted terminal request facts to an independent store. Overview, request logs, and caller-key statistics are read-only Admin APIs. It is off by default. External observers do not populate these queries. Core still does not perform billing. |
| Interactive debugging | Implemented | Inspect redacted request logs and routing/usage details in a drawer, try streaming or non-streaming requests from the Playground, and copy model-specific connection snippets from Models Hub. |
| Deployment | Implemented | Start from a Linux binary or OCI image with SQLite, or run separate control and data planes with PostgreSQL and mTLS. See the [quickstart](quickstart.md). |

Engine collection supports up to 512 static endpoints per pool in one page, with eight workers, a 1 s endpoint timeout and a 4 s I/O budget. A successful scrape withdraws missing or duplicate normalized series (including aliases) immediately. Scrape failures retain samples only until their original expiry.

### OpenAI Chat response handling

These rules cover the standard HTTP proxy for `openai.chat`. Independent `PlanExecutor` implementations and other protocols have their own response handling.

- **Streaming.** For `stream: true`, declare `capabilities.streaming: "true"` on primary and fallback pools. The selected pool’s `openai-chat@builtin` setting `includeStreamUsage: true` supplies `stream_options.include_usage: true` only when omitted. An explicit client value, including `false`, wins. Actual usage depends on the upstream.
- **Response mode.** A successful streaming request requires SSE. A non-streaming request expects JSON. A mode mismatch returns 502 before commitment. Upstream HTTP errors retain their status and body. The proxy can negotiate and decode gzip. Unsupported content encodings on success return 502.
- **Non-streaming JSON.** The proxy reads up to 4 MiB plus one byte after decompression. Within 4 MiB it checks for a single JSON object before forwarding. Empty, malformed or truncated bodies fail with 502. Larger bodies pass through with bounded buffering, regardless of whether the length is known. The proxy skips full JSON validation and reports usage as `missing` for these bodies, even if they contain token counts.
- **Deadlines and failures.** For JSON, `--first-content-timeout` covers the wait through the first upstream body bytes. Headers alone do not suffice. The remaining read uses the time left under `--request-timeout`. A timeout before commitment returns 504. After commitment, a read error or timeout interrupts the response and records failure. The gateway does not replay the inference.

[Response and routing tests](../internal/dataplane/httpserver/chat_contract_test.go) · [Size and deadline tests](../internal/dataplane/httpserver/chat_json_budget_test.go) · [Compression and stream tests](../internal/dataplane/httpserver/stream_terminal_test.go)

### Observer delivery limits

Each HTTP server reserves 12 simultaneous plugin mount IDs and four independent host observer positions. Each active target has four workers and 28 FIFO waiting slots. The server therefore admits at most 64 running and 448 waiting deliveries. A slot reserves 8 KiB for bounded input text, including correlation IDs and failure history (256 KiB per target, 4 MiB total). This excludes runtime snapshots, encoded output, plugin memory and transport buffers.

A full queue, an excess target or an oversized event causes a local drop without waiting for capacity. Revisions of the same mount share its quota. Each job pins its original runtime through callback return. Idle targets are removed immediately. The two-second delivery deadline starts on dequeue. Cancellation cannot free a running slot until the local callback returns. A remote process may continue after RPC cancellation. Stop ingress and finish handlers before waiting for drain. A canceled wait does not prove drain.

After drain, count each event/target pair once as locally dropped, accepted, plugin-dropped, invalid acknowledgement, timeout or other error. Late outcomes are counted as timeouts on return. Unknown outcomes are never replayed.

### Upgrading external plugins on v1

The wire numbers and plan format are unchanged. Before rolling out a new DP, inventory every dependency on previously copied maps and terminal events. Update plugins first, test old and new hosts with the same synthetic requests, then drain old hosts. During mixed operation an old host may still disclose extra fields. Keep sensitive data out of configuration, IDs and capability labels. An unsupported required input must block rollout. Never substitute an anonymous or default quota bucket.

- Only RequestAdmit receives the authenticated subject ID and authentication domain (each at most 256 UTF-8 bytes, no NUL, CR or LF) and optional trusted Auth `tier` matching `[A-Za-z0-9_.-]{1,64}`. Invalid identity or tier fails closed before RPC. Never map raw credentials or client-controlled labels to these fields. Lease callbacks retain the original lease identity.
- Match and both Filters receive candidate IDs and generations without attributes. Select adds only decimal uint32 `cost_units`, `latency_ms` and `capacity` (1–10 digits, normalized). Score receives no candidate attributes. Pick alone receives aggregated scores and endpoint `pd_role` of `prefill` or `decode`. Unknown and malformed hints are omitted. Migrate custom role labels to these values or use explicit endpoint IDs in the sample picker. The existing 4 MiB gRPC message ceiling applies.
- Entry observers receive host-generated correlation IDs, bounded routing and outcome summaries, timing and reported usage. They never receive the caller subject, arbitrary attributes, headers, credentials or bodies. Use authorized host telemetry for subject statistics. RPC errors expose host classifications without peer messages. Recheck rejection, timeout and partial usage before enabling traffic.

Inference responses include a random host-generated `X-Request-ID` before the first write, including errors, unmatched routes and SSE. IDs grant no lookup rights. An optional internal host buffer records pinned execution, receiver and transport evidence separately. Dispatch can time out before a worker returns. Missing records or versions remain unknown. The buffer drops excess data and provides no durable delivery.

[Node SDK and proxy checks](../examples/node/README.md) cover a local published Chat Entry. Dashboard execution and impact lookups require compatible Admin support.

### Admin release visibility

`GET /admin/v1/capabilities` returns a short-lived, non-cacheable view of the caller's grants. The feature keys are action names except for `telemetry.overview`, `telemetry.logs`, `telemetry.executions`, `telemetry.callerKeyStats` and `observer.export`. A missing key grants nothing. Check the explicit all-scope flags before interpreting empty lists. Query availability describes the built-in reader. Application, time coverage, watermark and drops remain unknown (null) without evidence. The source version identifies the reader contract. For callers with `telemetry.export`, `observer.export` reports only authorized namespaces in the local group. A pinned external ConsumeEvents mount on a matching entry in the verified committed plan establishes enablement. Current matching admissions establish application. Neither implies delivery, storage or local query access. Recheck access on every operation.

With group-scoped `status.read`, read `GET /admin/v1/release-groups/{group}/status`. Top-level `converged` is true only for a nonempty group whose current sessions all match the committed revision and digest and have valid admission. False indicates observed divergence. An absent field means unknown, including expired sessions or sessions this CP cannot verify. Global status still requires global access.

Release detail, creation and replay omit per-instance records. Split status, diagnostics and group status report `memberSummary` counts. Applied members must match the committed revision and digest. Admitted members must also be ready and admitted for that revision. Missing evidence is never a count of zero. The bound Operator verifies the group, committed revision and digest and requires equal positive admitted and applied counts in `admission`. Raw session evidence stays in controlled acceptance tests. History and detail expose only permitted selection references. Preview keeps the v1 plan shape with execution data removed. Its digest identifies the internal candidate. Neither a projection nor a history page proves completeness. The server checks the durable baseline, the new compilation and any historical target, including implicit dependencies. A rollback requires both `releases.create` and `release.rollback` and must reproduce a committed plan under a new revision. A missing immutable copy blocks replacement. Machine credentials cannot use the capability view, preview, history list or rollback.

Human publication and rollback require an unchanged keyed preview and its process-local `previewRef`. The CLI, Admin API and Dashboard support this flow. Dashboard release links pin the group and release ID. They display the historical target, current desired revision and local application separately. Missing evidence remains unknown. Recover an uncertain submission by group and requestId via `GET /admin/v1/release-requests`. Use the returned release ID for details. The exclusive writer can read `GET /admin/v1/release-inventory` and explicitly account for retired receipts in a generation-bound, nonempty replacement. Drafts remain protected. The Operator consumes this inventory. See the [Admin contract](../api/admin/v1/README.md).

Run `bash scripts/test-a2-functional.sh` with Go 1.26.12, Docker and Dashboard dependencies installed via `npm ci` in `dashboard/`. The Redis fixture holds one stream across failed preparation and recovery. Two independently built Score plugins rank the same endpoints with the built-in highest-score picker. Two slow observers, one fast observer and host telemetry run before the stream finishes and the fixture rolls back. Score faults, revocation and Dashboard tests run separately. These checks do not verify a multi-DP deployment or real browser sessions.

### Split gateway admission (Beta.1, experimental)

Only verified CP/DP combinations may serve traffic. In the [earlier process checks](https://github.com/inferbraid/inferbraid/blob/b5258caf03a29ffbcece1b1db4df13873a65a49d/tests/upgrade/mixed.md), `ecf18551` and `e663c553` synchronized in both directions. Neither mixed pairing is safe for traffic. Isolate every ingress to old DPs and drain them first. Upgrade the CP and DPs, then reopen each DP only after a new session, authoritative refresh and admission proof. Repeat these steps on rollback without reusing old grants.

A populated split CP requires a [one-use cold-start witness](split-recovery.md) on every restart. Without it Admin readiness and control exchanges return 503.

The `split-ingress@v1` token in `hello.capabilities` is a compatibility filter only. A session without it can synchronize but cannot receive a new grant or count as admitted. Replacement retains the admission generation for withdrawal and requires fresh admission. The optional exchange response field `admission` carries the grant and release-group revocation watermark. The new split DP rejects inference with HTTP 503 without matching evidence. CP readiness, sync success and admission counts cannot establish isolation or actual traffic. Merged mode does not enable this barrier.

Each request, including a new stream on an existing connection or a static key request, checks the local session, admission generation, applied revision and digest, and watermark. The grant lasts at most 30 seconds from local exchange start. A separate authoritative revocation refresh lasts at most 5 seconds from local refresh start. Heartbeats and pushes cannot renew it. Session loss closes new admission. Existing streams can finish while authorization remains valid. Rejoining requires a current grant and a fresh, caught-up view. An admission gap also fences earlier queued work from sending after recovery.

The split host checks again before sending. It starts cancellation ahead of the earliest applicable revocation proof, CallerKey proof, key expiry or confirmed lease expiry. The experimental allowance is 200 ms for clock error, 2 s for stopping and 25 ms for timer scheduling. For a proof expiring at t0 + 4.9 s, the timer targets t0 + 2.675 s. Leases need more than 2.225 s remaining. A pending renewal cannot move this boundary. A failed or invalid renewal stops the attempt. Without evidence of eligibility for grace, both ordinary and emergency revocations cancel tracked uses on application. Replacing a CallerKey generation cancels all requests authenticated against the old set.

The split HTTP listener permits up to 64 concurrent requests and caps the write timeout at 5 s, preserving lower limits. The standard SSE proxy limits pending frame payloads to 1 MiB per stream (64 MiB in aggregate per listener). This excludes usage capture, runtime overhead and transport buffers. Run `go test -race ./internal/app -run '^TestSplitIngressStopTimeline$' -v -count=2` for synthetic t0, host cancellation and loopback handler exit. These budgets assume a trusted CP and current ledger. They provide no verified production bound for clock error or backend termination. Restored ledger currency, L7 isolation and Redis lease accounting still require deployment evidence.

## Roadmap

The [iteration plan](iterations.md) lists dependencies and acceptance cases. The table above defines current support.

| Feature area | Status | Direction |
| --- | --- | --- |
| More model APIs and stateful inference | Experimental | Expand beyond Chat, including stateful OpenAI Responses and additional provider protocols. |
| Disaggregated model serving | Experimental | Support prefill/decode execution in the live gateway. |
| Cache- and session-aware routing | Planned | Add more replica placement policies and privacy-scoped routing signals. |
| Broader plugin ecosystem | Experimental / Planned | The live external gRPC stages are PluginInfo, L1 RequestAdmit/Match/Filter/Select, L2 Filter/Score/Pick, and Observer ConsumeEvents. Evaluate WASM, CEL, and remote gRPC; open auth, transforms, and remaining admission stages when their host contracts are ready. |
| More management and storage options | Experimental / Planned | MySQL is experimental. The PostgreSQL telemetry adapter is experimental and has no production acceptance evidence yet. Admin gRPC and routing Explain in split mode are planned; reserved RPCs are not live yet. |
| Kubernetes Operator | Experimental | A fresh Operator binding reserves the empty `default` namespace and served group for a single writer. Disabling the token retains protection. No draft deletion or partial batches. Existing CRD data without ownership proof blocks publication pending migration. Transfer is an internal maintenance operation only. The Operator consumes this inventory. The separate [Operator](../operator/) module can reconcile supported Kubernetes resources through the Admin API. It is not part of the Core release artifacts. The real-cluster check, `make test-k8s-e2e`, is opt-in and is not a tag-release gate. |
| Gateway API and EPP | Planned | Add Kubernetes Gateway API integration and separately delegated endpoint selection. |

## Production acceptance

The [deployment guide](../deploy/core/README.md) covers production setup and
upgrade boundaries. Run the [production candidate gate](../tests/perf/README.md#production-candidate-workload)
with your model backends, ingress, and workload before accepting a rollout.
Published artifacts and passing mock tests do not establish production SLOs.
