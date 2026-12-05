# Features and roadmap

English | [简体中文](features.zh-CN.md)

**Implemented** means there is a runnable path for the scope stated. **Experimental** means an implementation or contract exists, but it is not part of the supported Core release path. **Planned** describes future work, not a delivery date. The verification column shows how to check the behavior; it does not certify every deployment or model.

| Area | Feature | Status | Scope and verification |
| --- | --- | --- | --- |
| Inference | OpenAI Chat JSON, SSE, and model listing | Implemented | Stable public model names and upstream model overrides. [Gateway E2E](../tests/e2e/); examples use mock models. |
| Routing | L1 pool selection and cross-pool failover | Implemented | Weighted selection and stage policies. Failover requires safe send evidence; uncertain sends are not replayed. [Routing E2E](../tests/e2e/full/). |
| Routing | L2 replica selection for self-hosted pools | Implemented | Stage filters, scores, and endpoint picks within the authorized set. [Routing E2E](../tests/e2e/full/). |
| Routing | External model APIs | Implemented | Exactly one static HTTPS endpoint per external pool, without L2 or discovery. Configure separate pools for L1 failover. |
| Routing | Dynamic endpoint discovery | Implemented | Session-bound updates, authorized writer ownership, and locally enforced freshness. An expired or empty view cannot send traffic. [Discovery E2E](../tests/e2e/dynamic_discovery_test.go). |
| Routing | Prefill/decode execution | Experimental | A typed plan and executor exist; the public HTTP gateway does not dispatch these plans. |
| Routing | Cache-aware routing and advanced replica policies | Planned | Extend the L2 contract without weakening candidate or send validation. |
| Plugins | Built-in plugin stages | Implemented | Typed stages with version-pinned instances, stage allowances, and host-owned transport. The runtime catalog identifies publishable mounts. |
| Plugins | Third-party Protobuf over Unix sockets | Implemented | L1 `Match` and `Filter`, L2 `Filter` and `Score`. See the [developer guide](plugins.md) and [runnable scorer](../examples/plugins/l2-score-grpc/). |
| Plugins | External auth, admission, leases, transforms, and observers | Planned | Full pluggability is the design goal; each new stage needs a host call site, a permissions model, and a complete release-path test. |
| Plugins | WASM/CEL and remote gRPC | Experimental | WASM/CEL have fixture coverage; remote TCP and these carriers are not enabled for public gateway releases. |
| Access | Admin, caller, and upstream credentials | Implemented | Separate trust domains, scoped grants, and host-owned credential injection. Admin defaults to loopback in merged mode. |
| Access | CallerKey scopes, expiry, rotation, and hot sync | Implemented | Omitted fields preserve existing restrictions. A local view must be refreshed from the Store; stale views fail closed. Use matching CP/DP versions during rollout. |
| Access | Soft and hard revocation for pinned versions | Implemented | Plugin and upstream credential revocations gate fresh use and new releases, including rollback; hard revocation cancels tracked local work after the DP receives it. [Revocation E2E](../tests/e2e/revocations_test.go). |
| Publishing | Draft, preview, publish, and rollback | Implemented | Prepare, commit, apply, admission, and convergence are distinct. [Architecture](architecture.md#the-configuration-path). |
| Operations | Admin REST, CLI, embedded Dashboard | Implemented | Manage and publish configuration without direct Store access. Explain uses an applied local runtime in merged mode only. |
| Operations | Split Explain and Admin gRPC | Planned | A CP release record alone does not identify a live DP's routing view. The reserved Admin gRPC API does not serve requests. |
| Protocols | Stateful OpenAI Responses and other vendor adapters | Experimental | Contract and adapter work is not a publishable protocol. Responses needs shared state ownership before the route can be enabled. |
| Observability | Bounded events, metrics, and upstream token usage | Implemented | Redacted async observer delivery, explicit dropped-event counts, and upstream-reported usage. No Core pricing, billing, or durable event delivery. |
| Deployment | Linux binary, OCI image, merged mode with SQLite | Implemented | [Quickstart](quickstart.md) covers installation and publishing the first model. A single node is not an HA topology. |
| Deployment | Split CP/DP, mTLS, and PostgreSQL | Implemented | [Deployment notes](../deploy/core/README.md) cover identities and session routing. `make test-store-pg`, `make test-integration-pg`, and `make test-upgrade-required` exercise real PostgreSQL with mock upstreams. |
| Deployment | MySQL Store | Experimental | An optional real-service Store suite exists; MySQL is not covered by the required split-topology release gate. |
| Deployment | Kubernetes CRD reconciliation | Implemented | The [separate Operator module](../operator/) uses Admin, not Core internals. `make test-k8s-e2e` exercises a disposable Kubernetes API server and the real gateway; validate deployment on the target cluster separately. |
| Deployment | Gateway API and Endpoint Picker Extension (EPP) | Planned | Neither Gateway API translation nor delegated endpoint selection is part of the current Core release. |
| Reliability | Drain, handoff, and forced cancellation accounting | Implemented | Local lifecycle and recovery gates distinguish graceful drain from force and session loss. Real L7 behavior depends on the deployed ingress. |
| Reliability | Production model, ingress, capacity, and recovery evidence | Planned | Record real engine versions, measured limits, drain behavior, tested rollback, and recovery targets per topology. Mock runs do not establish SLOs. |
| Release | Tag-driven binary and digest-pinned image | Implemented | Go, API, Dashboard, PostgreSQL, and recovery checks run before publication. Anonymous download and pull are verified separately by the release workflow. |

## Production acceptance

- Choose a topology. Use persistent storage and back up the Store and its wrapping key together. For split deployments, provision per-instance mTLS identities and keep every control exchange, shard, and credential request on the same CP for that session. The default Kubernetes manifests are not HA.
- Use `--production`, provision a dedicated Admin token, and keep Admin, sync, and metrics on the management network. Terminate client TLS at a trusted ingress and block direct access to plaintext listeners. If proxying the Dashboard, overwrite `X-Forwarded-Proto` at the trusted ingress. Do not use the development bypass flags.
- Upgrade to matching Core versions before serving CallerKey traffic with ordered synchronization. Do not mix old CallerKey writers with new controllers. Before upgrading, validate that every committed external pool has exactly one HTTPS endpoint. Test restore, rollback, and draining on the chosen topology.
- Run the repository's [`production-gate-v1`](../scripts/verify-production-candidate.sh) with the actual candidate, model backends, versioned capacity thresholds, and HTTP/2 ingress. Fill in the [threshold configuration example](../tests/perf/testdata/production_gate.example.json) with targets for that topology, and record the results. A published binary or image and passing local tests are not production acceptance.
