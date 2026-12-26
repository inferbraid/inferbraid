# Develop a third-party routing plugin

English | [简体中文](plugins.zh-CN.md)

Implement a public gRPC service and run it behind a local Unix socket. Your plugin can participate in pool and replica selection without patching or rebuilding InferBraid. The deployment operator installs the plugin; an Admin declaration mounts the installed version.

| Published stage | Mount location | Result |
| --- | --- | --- |
| `L1.Match` | `ModelRoute.l1Pipeline.match` | Preferred pool IDs from the current candidates |
| `L1.Filter` | `ModelRoute.l1Pipeline.filter` | Pool IDs that may continue to selection |
| `L1.Select` | `ModelRoute.l1Pipeline.select` | One authorized pool. Only unsigned 32-bit cost_units, latency_ms and capacity hints are projected. Missing hints remain absent. Empty or unknown IDs fail closed. |
| `L2.Filter` | `BackendPool.l2Pipeline.filter` | Replica IDs that may continue within a `self_hosted` pool |
| `L2.Score` | `BackendPool.l2Pipeline.score` | A finite score in `[0, 1]` per scored candidate; the host combines scores and passes `aggregated_scores` to `L2.Pick` |
| `L2.Pick` | `BackendPool.l2Pipeline.pick` | One authorized replica ID and an optional registered execution plan (`plan_type`, `plan_version`, `execution_plan`) |

External RequestAdmit and ConsumeEvents are also available. External authentication and transforms remain unavailable. Neither are TCP, WASM, or CEL for this path. `L2.Pick` is always fail-closed (`failurePolicy: skip` is rejected), and its `execution_plan` payload is bounded and revalidated by the host against the pool's authorized endpoints and generations. Non-default execution plans (such as future disaggregated prefill/decode engine protocols) require a matching host `PlanExecutor` registration and fail closed when unconfigured. The [Go SPI stage catalog](../sdk/go/plugin/stages.go) defines where a stage is valid; that alone does not make it executable in Core. An RPC in the schema does not imply support. `Explain` and Shadow do not call these external services.

## 1. Run the example

From the repository root on Linux, with the Go toolchain from `go.mod`, Bash, Python 3, and curl:

```bash
bash ./examples/plugins/l2-score-grpc/run.sh
```

The script starts a gateway, a scorer, and two mock model servers. It saves drafts through Admin, previews and publishes them, waits for application and admission, and sends a Chat request. Success includes `Selected endpoint: preferred`. The script cleans up its own processes and temporary files.

Read the [scorer implementation](../examples/plugins/l2-score-grpc/main.go) and [walkthrough](../examples/plugins/l2-score-grpc/README.md) to see the service registration, catalog, and Admin payloads.

To run an end-to-end `L2.Score` -> `L2.Pick` chain (and see how `L2.Pick` consumes `aggregated_scores` or emits a `prefill-decode/v1` execution plan), run:

```bash
bash ./examples/plugins/l2-pick-grpc/run.sh
```

Read the [picker implementation](../examples/plugins/l2-pick-grpc/main.go) and [walkthrough](../examples/plugins/l2-pick-grpc/README.md) for single-endpoint and `prefill-decode/v1` mount configurations.

## 2. Implement the contract

Use [`plugin.proto`](../api/plugin/v1/plugin.proto) to generate bindings for your language. Go implementations can import `github.com/inferbraid/inferbraid/api/plugin/v1`.

Implement `PluginInfo.Describe`, `PluginInfo.ValidateConfig`, and the declared methods of the `L1` or `L2` service. For a scorer named `demo-score@v1`:

1. **`Describe`** returns `name=demo-score`, `version=v1`, `category=l2`, `runtime=grpc`, `stages=["Score"]`, `implementation_id=example/l2-score-grpc/1`, and `contract_version=inferbraid.plugin.v1`. The supported path accepts no additional required host capabilities or permissions. A manifest is a declaration, not a grant; the host checks permissions for the exact mount before creating an instance.
2. **`ValidateConfig`** checks the JSON mount configuration. The example expects a `preferredId`, as in `{"preferredId":"preferred"}`. Use the `config` on each decision request: different mounts of the same version can have different configurations. Do not copy one mount's config into service-wide state.
3. **`Score`** returns each scored ID once, and only for IDs in `candidates`. A missing score is distinct from a score of zero. An empty result does not satisfy a required scoring stage. Respect the RPC deadline and cancellation.

The gateway sends routing metadata, candidates, mount configuration, and call context. It does not send the request body, caller identity, caller token, or upstream credential. Keep secrets out of the config. The gateway revalidates the result and owns the network call to the upstream.

The v1 `RequestMeta` on the wire is an allowlist: operation, route key,
response mode, required capabilities, input-token estimate, and explicit
budget. The Go adapter's `RequestMeta.Extensions` stays local; it is not a
way to add wire fields or trusted caller attributes. Cache and session
routing hints are planned. Any such hint must have a typed, versioned
contract, an approved stage and mount permission, and a bounded,
namespace-scoped value supplied and filtered by the host. A plugin that
requires an unsupported hint must fail preparation rather than receive raw
extensions or silently use a weaker policy.

### JSON configuration compatibility

Entry, ModelRoute and BackendPool writes require unique member names in each
JSON object, including objects in arrays. After JSON escape decoding,
aliases of the same host struct field (such as `config` and `Config`) count as
duplicates. Plugin-defined JSON and map keys
remain case-sensitive. The same name in separate objects is valid. Admin returns
HTTP 400 before saving an ambiguous draft. Correct the source and submit a
new revision if an older selection fails this check during preview or release.
The CLI checks these declarations before decoding the input file.

Plan configuration preserves integer literals exactly. Fractional and exponent
forms keep v1 numeric normalization. Older readers can round large integers
and compute a different digest. Upgrade all participating plan readers before
publishing configurations with integers outside the exact float64 range.
Previously rounded values cannot be recovered from an old plan.

## 3. Install and mount a version

### Deployment approval and migration

A catalog alone now fails startup. Unsigned catalogs require `--development-plugins` on all roles, exclusively for isolated development. This flag conflicts with `--production` and `--plugin-trust-file`. Core ships no trust anchor.

1. The publisher signs exact Go `json.Marshal` bytes of [ReleaseManifest](../internal/plugins/runtime/grpc/installation.go) with Ed25519. Use `linux/<GOARCH>`, `inferbraid.plugin.v1`, catalog stage order, empty `Dependencies` array and future RFC3339 `SupportedUntil`. Hash exact executable bytes and raw catalog configSchema JSON (zero bytes if absent). All digests are lowercase SHA-256 hex without a prefix.
2. Deployment security independently authenticates the publisher key and approves the exact manifest digest, version and configuration. On CP and each DP provision a root-managed JSON object up to 1 MiB keyed by `name@version`. Each `Installation` contains `Publisher`, pinned raw 32-byte `PublicKey`, `ApprovedDigest`, original `Manifest`, `Signature`, local `Socket`, numeric `PeerUID` and `Approvals` (an array of exact `Namespace`, `ReleaseGroup`, `Resource`, `MountID`, `Stage`, `ConfigSHA256` tuples, hashing compiled mount bytes after removing Score options). Use standard base64 for the three binary fields. Never import approvals from the plugin or catalog. Retain each DP record and verified file inventory. See the [ephemeral signed split fixture](../tests/integration/signed_plugin_linux_test.go).
3. For the example below, set `"peerUid": 19042` (dedicated nonzero UID per version) and `"socket": "/run/inferbraid/demo-score@v1/rpc"`. Install the self-contained static ELF as `plugin` beside the socket. Use the same Linux architecture throughout. A trusted supervisor must seal the version directory before Prepare. Proof, executable and all ancestor directories require root ownership, no symlinks and no group/other writes. Deny writable aliases, listener transfer, extra code loading and in-place replacement. Restrict socket access to the gateway. DP needs Linux peer credentials and permission to stat `/proc/<pid>/exe` in the same PID namespace. Missing access fails closed. Limit CPU, memory, PIDs, files, egress and secrets outside Core.
4. Before upgrading, publish and admit a transition revision without unsigned external mounts, drain old installations and upgrade all roles together with `--plugin-catalog-file /etc/inferbraid/plugins.json --plugin-trust-file /etc/inferbraid/approved.json`. Keep the declaration implementation ID. Publish a fresh revision. The plan reserves `signed-sha256:<manifest digest>` in the implementation ID slot. Unsigned plans cannot activate in trusted mode. Proof changes require restart and Prepare. Expiry blocks new preparation. Use revocation for active work.

Replace legacy unscoped `Configs` records before upgrading. For example, `{"Namespace":"default","ReleaseGroup":"local","Resource":"pool/pool-a","MountID":"pool-a-score","Stage":"Score","ConfigSHA256":"<approved digest>"}` grants only that tuple. Both compilation and Prepare check the complete tuple. Missing scope never grants access. On a cold merged start, if the committed plan fails Prepare, Admin remains available while data readiness and inference return 503. Use the exact compiled stage scope as Resource. If the former admission is Unknown, inspect `GET /admin/v1/release-groups/{group}/status`. Only after independently confirming termination of the former process, create a withdrawal for its exact admission generation and submit termination evidence via `PUT /admin/v1/withdrawals/{id}/termination-confirmation`. A restart alone proves neither isolation nor drain. Publish a corrected revision against the committed revision through Admin and wait for admission. Before catalog rollback, publish and admit the transition configuration again as a new revision and drain. Never restore trust by enabling unsigned mode.

Prepare checks approval, peer, executable inode and digest, Describe and ValidateConfig. Inference performs no disk or signature checks. Client-side idle recycling is disabled for pinned connections. Disconnect permanently isolates that instance. Restore the approved process and prepare a fresh revision even after a same-UID restart. Requests and leases stay pinned. Investigate cleanup warnings and reconcile abandoned leases at the plugin. RPC limits are 4 MiB each way, 32 concurrent calls per instance, 2 s per call and 5 s warmup. Shorter host limits apply. Cancellation may leave remote work running.

Decision calls carry mount configuration. RequestAdmit and Observer each require one approved configuration per version for the process lifetime. Keep admission namespace and event sink fixed. ValidateConfig must never mutate global state. Use a separate version and process for another policy or sink.

Run the [Linux checks](../scripts/test-signed-plugins.sh) with a local, approved, native-architecture image. They grant SYS_PTRACE only inside disposable network-isolated test containers for peer inspection.

```sh
PLUGIN_TEST_IMAGE="$LOCAL_TEST_IMAGE" scripts/test-signed-plugins.sh
```

### Isolated development example

Run the plugin on an absolute, version-specific socket in a directory controlled by the deployment operator. Add the installation to a local JSON catalog, for example `plugins.json`:

```json
[
  {
    "name": "demo-score",
    "version": "v1",
    "implementationId": "example/l2-score-grpc/1",
    "category": "l2",
    "stages": ["Score"],
    "configSchema": {
      "type": "object",
      "additionalProperties": false,
      "properties": {"preferredId": {"type": "string", "enum": ["preferred"]}}
    },
    "sensitivePolicy": "deny",
    "configScopes": [
      {"namespace": "default", "releaseGroup": "plugin-demo", "resource": "pool/mock-pool", "mountId": "mock-pool-score", "stage": "Score"}
    ],
    "socket": "/run/inferbraid/plugins/demo-score/v1/score.sock"
  }
]
```

Pass `--development-plugins --plugin-catalog-file /path/to/plugins.json` to Core. For separate CP and DP processes, configure a catalog on the CP and on every DP in the release group. Each DP must be able to connect to the socket in its own catalog. In Docker, mount the catalog and socket directory into the container and use the container's absolute socket path in the catalog. Restrict write access to the catalog and socket directory.

This example uses the release group `plugin-demo` and namespace `default`. The first scorer on the self-hosted pool `mock-pool` uses its default mount ID and prefers endpoint `preferred`. If you change those values, update the host approval scope as well. See [external configuration validation](admin-evidence.md).

In the Dashboard **Plugin center**, select the external version `demo-score@v1` and check the namespace, release group, implementation ID and stages. Load an existing declaration to review its impact. For a new version, users with read and write access can confirm creation of a draft containing only catalog metadata. This step does not upload software, edit configuration or publish changes. If the generic configuration editor is read-only, an authorized administrator must review the host policy and submit the pool configuration below through the Admin API. After publication, check application in the target group and verify request evidence.

Alternatively, create the `PluginVersion` draft with `PUT /admin/v1/namespaces/{ns}/plugins/demo-score/versions/v1` using the [Admin REST API](../api/admin/v1/openapi.yaml):

```json
{
  "category": "l2",
  "carrier": "grpc",
  "implementationId": "example/l2-score-grpc/1",
  "stages": ["Score"]
}
```

The declaration must match the installed implementation and cannot provide a socket address. Add a mount to a `self_hosted` pool:

```json
{
  "l2Pipeline": {
    "score": [
      {"active": "demo-score@v1", "config": {"preferredId": "preferred"}}
    ]
  }
}
```

This is a fragment of the pool spec, not a complete pool declaration. Keep the existing endpoints, model, protocol, and other stages. Preview the release with the exact plugin version and the affected resource revisions, then publish. At preparation time the DP connects to the plugin, compares `Describe` with the catalog, and runs `ValidateConfig`. An incompatible or unreachable plugin blocks activation for that candidate. Test inference only after the plan has applied and the DP is admitted.

## 4. Diagnose and upgrade

- Start with `GET /admin/v1/plugins` to check the advertised capability. Use preview output for missing or incompatible declarations, and release status and plugin logs for preparation failures.
- Test failures as well as score changes: reject invalid config, return only known IDs, and check that output validation does not send requests to unauthorized backends.
- Ship changed behavior as a new `name@version` on a new socket path. Keep the old implementation available while any active plan or in-flight request still references it.

## 5. Run the Linux governance demo

From the repository root, run the combined gateway with two mock OpenAI backends, separate v1 and v2 admission subprocesses and a test observer served over gRPC in the test process.

```sh
go test -v -count=1 ./tests/e2e/full -run '^TestExternalGovernanceThroughGateway$'
```

The test installs both sockets in the catalog and publishes v1. A capacity rejection returns 429. Four JSON responses exercise cumulative input/output/total counts (8/16/24), absent usage (no semantics), partial usage (4/absent/absent) and explicit zeros. Each successful request must produce a usage event and a completion with the same request ID and expected usage within three seconds in this controlled run. Observer delivery remains best effort.

Keep the log for all three revisions. While SSE lease `v1-6` stays open on pool A, v2 first hits a refused connection, then safely retries on pool B (1/2/3). Two attempts share one admission, release and completion. Look for a v1 renewal after upgrade, then a single release when the stream finishes. The test republishes the original selections as a new revision, verifies `v1-7`, then stops v1 and expects 503. The two rejections add no upstream calls. Expect six calls on A, one on B and seven successful completions. This fixture does not validate Redis, real engines, split deployment or production readiness.


A committed status is preserved even if the stream or body later fails. A cancellation, timeout, interrupted transfer or upstream HTTP error produces `request.failed`. The usage event retains captured upstream counts with `clientVisible=false`. An interrupted 200 is excluded from successful requests without relabeling the HTTP status as 5xx.

Run `bash examples/plugins/redis-rate-limit/run.sh` to exercise two real example plugin processes with matching per-process policies, in-memory quota and mock inference. It checks cancellation, 429 with no extra inference, upgrade and rollback on Linux (Docker on non-Linux hosts).

## 6. Compare pool policies

Run `go test -v ./tests/e2e/full -run 'TestPolicyBaseline|TestRestrictedSelect'` on Linux. The second test runs a local gRPC test plugin. Two concurrent gateways use different configurations to filter two positive-weight pools. With no cost hint the test selector chooses its only remaining candidate. Zero-weight, filtered, unknown and empty IDs, timeouts and a disconnect during Select produce zero upstream calls. The reduced hint projection applies only to Select, not Match or Filter. The first compares offline policy decisions on 3,000 synthetic requests with equal weights. Every tenth request uses the weighted result to simulate missing hints. Mean (cost units, latency hint in ms, capacity units) was (2.01, 49.80, 46.57) for weighted, (1.10, 77.00, 22.88) for minimum cost, (2.90, 23.00, 31.88) for minimum latency and (2.00, 50.00, 85.88) for maximum capacity. These are declared pool hints, not measured performance or billing. The selector owns any fallback on missing hints. The host rejects invalid results.

## Try the standalone Score scaffold

Run from the repository root in an isolated Unix environment with Go 1.26.12 and
`sha256sum` or `shasum`. Only run third-party builds and tests in isolation.

```bash
dir="$(mktemp -d)/my scorer"
scripts/plugin-tool.sh init demo-score "$dir"
scripts/plugin-tool.sh test "$dir"
(cd "$dir" && GOWORK=off go run .)
```

The module includes checksum-pinned public Go bindings. It needs a Go module
proxy or cache for gRPC and its dependencies. Keep the copied bindings in a
separate process from Core to avoid registering the same descriptors twice.
Register `demo-score@v1` with implementation ID `example/demo-score/1`.
Use this Score mount, replacing `preferred` with an endpoint ID from your pool.

```json
{"active":"demo-score@v1","config":{"preferredId":"preferred","weight":1,"optional":false}}
```

The compiler removes `weight` and `optional` before invoking the scorer. An empty
object becomes empty bytes. Both validation and scoring require exactly one
non-blank string field named `preferredId`. Missing or unknown fields cause
warmup to fail. The matching candidate scores 1 and all others score 0.
If the target is absent, every score is 0.

On Linux, run `go test -count=1 -v ./tests/e2e/full -run '^TestScaffoldScoreRelease$'`
to generate the plugin, publish it through Admin and verify that rejected
updates leave the previous release serving traffic.

It prints its private socket path on startup. For a custom `-socket`, use an
unused path in your own mode-0700 directory. SIGTERM allows one second for
in-flight calls before forced stop. The example limits inbound RPCs to 1 MiB.

Run `scripts/test-plugin-tool.sh` to exercise the CLI with fresh caches and the
race detector. The generated tests check local RPC behavior and malformed wire
fixtures. Gateway rejection and upstream counts require separate Linux E2E tests.
