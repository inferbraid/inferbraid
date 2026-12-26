# InferBraid architecture

English | [简体中文](architecture.zh-CN.md)

InferBraid gives applications a stable model name and lets operators publish changes to the backends behind it. The control plane compiles declarations and coordinates releases. The data plane runs inference from a local execution plan. Routing is split into **L1 pool selection** and **L2 replica selection**.

![InferBraid architecture: versioned releases, two-level routing, and external decision plugins](../assets/architecture.svg)

## What each component owns

| Component | Purpose and boundary | Start here |
| --- | --- | --- |
| Dashboard, CLI, and Admin REST | Manage drafts, preview and publish revisions, and inspect live status. These clients do not serve inference traffic or write to the Store directly. | [Dashboard](../dashboard/), [CLI](../internal/cli/), [Admin OpenAPI](../api/admin/v1/openapi.yaml) |
| Control plane (CP) | Own declarations and revisions, compile plans, coordinate readiness and activation, and deliver versioned configuration and runtime updates. | [Admin](../internal/control/admin/), [compiler](../internal/control/compiler/), [release coordinator](../internal/control/release/) |
| Configuration Store | Hold authoritative control-plane state, including declarations, release records, and revocations. The CP owns transactions; the DP does not open a Store connection. | [Go Store SPI](../sdk/go/store/), [implementations](../internal/control/store/) |
| Control sync | Deliver versioned plans and runtime updates, report preparation and application, and track which sessions may take traffic. It is not the application-facing inference API. | [Sync contract](../api/sync/v1/), [CP hub](../internal/control/sync/), [DP client](../internal/dataplane/sync/) |
| Data plane (DP) | Match incoming requests, authorize callers, route with a local plan and runtime view, and stream responses. It has no per-request dependency on the CP or Kubernetes. | [HTTP server](../internal/dataplane/httpserver/), [request pipeline](../internal/dataplane/pipeline/) |
| Protocol adapters | Decode wire requests into the metadata used by routing and handle protocol-specific encoding. Keep vendor payload formats out of L1/L2 policies. | [Built-in adapters](../internal/plugins/builtin/protocol/) |
| Plugin runtime and stage runner | Load the implementation pinned by the plan, validate mount config, and dispatch each stage with scoped inputs. The host checks stage outputs before acting on them. | [Runtime](../internal/plugins/runtime/), [Go SPI](../sdk/go/plugin/), [external plugin guide](plugins.md) |
| Upstream execution and transport | Turn an authorized scheduling decision into an HTTP attempt. Validate the target, inject the upstream credential, manage deadlines and backpressure, and track whether a request could have been sent. | [Proxy](../internal/dataplane/proxy/), [transport](../internal/dataplane/transport/) |
| Runtime views and signals | Keep local endpoint, health, and scheduling inputs available to the DP. Signal collection runs separately from inference; a signal is input to a policy, not permission to create a target. | [Discovery view](../internal/dataplane/discovery/), [signal store and scheduler](../internal/dataplane/signals/) |
| Observers | Consume bounded, redacted request and usage events off the request path. They do not authorize a call, control routing, or own durable billing delivery. | [Built-in observers](../internal/plugins/builtin/observer/) |
| Kubernetes Operator | Reconcile supported Kubernetes resources through the Admin API, outside Core. Core itself does not import Kubernetes clients or query the Kubernetes API on the request path. | [Independent Operator module](../operator/) |

`merged` runs both planes in one process with separate responsibilities and a local SQLite Store. Separate `cp` and `dp` processes communicate over mTLS for control sync and credential delivery. Only the CP connects to the configuration Store. See the [quickstart](quickstart.md) for merged mode and configuration flags.

## Resource model

| Resource | What it configures |
| --- | --- |
| `Entry` | Listener, Host and path match, request protocol, caller authentication, and release group. |
| `ModelRoute` | Model alias or route key under an entry, operation, eligible pools, weights, and L1 stages. |
| `BackendPool` | Upstream model and protocol, endpoints, optional upstream credential, and L2 stages for `self_hosted` pools. The `external` kind skips L2. |
| `PluginVersion` | A named implementation version such as `demo-score@v1`. It does not install a plugin or grant access to a socket. |
| `Credential` | Upstream secret material managed separately from the caller's identity. Plans refer to a credential version. |
| `CallerKey` | Inbound API key for a caller, with entry and model restrictions. Key changes sync separately from routing-plan releases. |

`namespace` defines resource identity and authorization; `releaseGroup` defines which runtime members receive a release. Neither is the caller's identity. The starter deployment uses `default` for both. The client sends the public alias in `model`; the pool can map it to a different model name upstream.

## The configuration path

1. **Write a draft.** Save resources through the Dashboard or Admin API. A saved revision does not change traffic. Use the revision returned by the API to prevent overwriting an update from another editor.
2. **Preview.** Send a stable requestId, release group, baseline and selected resource revisions to `POST /admin/v1/releases/preview`. The CP compiles the plan and resolves the referenced implementations and dependencies. A preview is not an activation.
3. **Publish and prepare.** Submit to `POST /admin/v1/releases` with the unchanged preview input and its previewRef. Recover a lost response through `GET /admin/v1/release-requests` with releaseGroup and requestId. The CP coordinates preparation with the applicable serving DPs. A DP checks its required implementations and preheats the candidate; a rejection blocks that release without replacing the active revision.
4. **Commit, apply, and admit.** The CP commits after the gate passes. Each DP applies the plan and becomes eligible for traffic once admission is open. Release acceptance, commitment, and convergence are distinct. Inspect `GET /admin/v1/releases/{id}` and `GET /admin/v1/status`; use the data listener's `/readyz` to check the local instance.

A version swap governs new requests. An in-flight request keeps references to the plan and plugin implementations it started with, subject to revocation rules. Rolling back uses a new release; it does not undo revocations. Publish through Admin rather than editing runtime snapshots by hand.

The DP advertises its supported plan schemas and runtime capabilities when opening a control session. The CP checks the plan format and required capabilities against each admitted gate member before sending the candidate and before committing. The DP independently verifies the plan identity, digest, and compatibility before use. `plan/v1` has frozen canonical bytes; see the [plan contract and mixed-version upgrade sequence](../api/plan/v1/README.md).

Revocation targets a pinned `namespace/name@version` within a release group. The CP rejects a new candidate that depends on a revoked version; the DP checks its local revocation view before new use. Hard revocation also cancels tracked local work after the DP applies it. CallerKey and discovery updates also use local views with expiry. A stale dependency can block new requests without adding an inference-time RPC to the CP.

## The inference path

1. A client sends `POST /v1/chat/completions` with an entry-matching Host, a model name, and a caller API key.
2. The gateway matches the entry, decodes the request, authenticates the caller, and checks model access before scheduling.
3. **L1** works with eligible pools. Policies can express preferences, remove candidates, or use built-in weighted selection. A plugin cannot add a pool the host did not authorize.
4. **L2** runs only for a `self_hosted` pool. Filters remove ineligible replicas, scorers contribute to the ranking, and the host validates the result before using it. An `external` pool skips replica scheduling and requires exactly one static HTTPS endpoint. Use distinct pools for L1 failover.
5. The gateway validates the selected target and sends the request using the pool's upstream credential if configured. It does not send the caller's API key upstream. The gateway does not replay a possibly sent request or retry after committing a response to the client.
6. The adapter returns JSON or relays SSE. Usage reflects token counts reported by the upstream, including absent or partial reports. Scheduling estimates are not usage or billing records.

## Plugin architecture

**Full pluggability is a design goal.** Protocol handling, authentication, routing, transforms, signals, observation, upstream execution, and storage have different lifetimes and trust boundaries. Their contracts are stage- or role-specific. The host still owns authorization, credential delivery, target validation, the transport, and release activation.

Built-in implementations ship with Core. Third-party routing services run as separate processes and use the public [plugin Protobuf contract](../api/plugin/v1/plugin.proto) over a local Unix socket. Deployment operators install allowed versions; mount declarations reference those versions. A plugin receives only the data its stage needs, and a score or filter result cannot widen the authorized candidate set. The current public stages and an end-to-end example are in the [plugin development guide](plugins.md).

## Developer integration paths

- **Integrate an application.** Start with [binary or Docker deployment](quickstart.md). Use `/v1/chat/completions` for inference; use the Admin API or CLI for configuration. Keep the two credentials and listener addresses separate.
- **Automate configuration.** Read the [OpenAPI document](../api/admin/v1/openapi.yaml) for request bodies and status. The [standalone example](../examples/standalone/) shows draft writes, explicit revision selections, release status, and a real gateway request without a hosted model.
- **Add a routing decision.** Use the [third-party plugin guide](plugins.md) and [L2 scorer example](../examples/plugins/l2-score-grpc/). Test by publishing a plan and observing which backend actually handled the request.
- **Change Core.** Start with the package that owns the behavior in the component table, and keep public interfaces under [`api/`](../api/) or [`sdk/go/`](../sdk/go/). Run `make check` for Core, Operator, and contract checks; run `make test-e2e` for gateway changes. See [CONTRIBUTING](../CONTRIBUTING.md) for toolchain details and the required checks.

## Current scope

- Public examples cover static backends, OpenAI Chat JSON/SSE, caller API keys, and an embedded Dashboard on a single Core instance backed by SQLite. They use mock models, so they do not establish compatibility with a specific inference engine, high availability, or a production SLO.
- The live third-party extension path covers L1 `Match` / `Filter` and L2 `Filter` / `Score` / `Pick` over Protobuf and a local Unix socket. Other external stages and TCP, WASM, or CEL are outside that path. An interface or test fixture alone is not a supported release route.
- The Kubernetes Operator is a preview module. Core tag releases do not publish Operator artifacts, and the real-cluster check is opt-in rather than a release gate. See the [Operator module](../operator/).
- Gateway API integration and Endpoint Picker Extension (EPP) delegation are not part of the current Core release scope.
- See the [feature matrix and production acceptance scope](features.md) for all implemented, experimental, and planned features.
