# Develop a third-party routing plugin

English | [简体中文](plugins.zh-CN.md)

Implement a public gRPC service and run it behind a local Unix socket. Your plugin can participate in pool and replica selection without patching or rebuilding InferBraid. The deployment operator installs the plugin; an Admin declaration mounts the installed version.

| Published stage | Mount location | Result |
| --- | --- | --- |
| `L1.Match` | `ModelRoute.l1Pipeline.match` | Preferred pool IDs from the current candidates |
| `L1.Filter` | `ModelRoute.l1Pipeline.filter` | Pool IDs that may continue to selection |
| `L2.Filter` | `BackendPool.l2Pipeline.filter` | Replica IDs that may continue within a `self_hosted` pool |
| `L2.Score` | `BackendPool.l2Pipeline.score` | A finite score in `[0, 1]` per scored candidate; the host combines scores and selects a replica |

Other external stages, including authentication, leases, transforms, and observers, are not enabled in the live gateway. Neither are TCP, WASM, or CEL for this path. The [Go SPI stage catalog](../sdk/go/plugin/stages.go) defines where a stage is valid; that alone does not make it executable in Core. An RPC in the schema does not imply support. `Explain` and Shadow do not call these external services.

## 1. Run the example

From the repository root on Linux, with the Go toolchain from `go.mod`, Bash, Python 3, and curl:

```bash
bash ./examples/plugins/l2-score-grpc/run.sh
```

The script starts a gateway, a scorer, and two mock model servers. It saves drafts through Admin, previews and publishes them, waits for application and admission, and sends a Chat request. Success includes `Selected endpoint: preferred`. The script cleans up its own processes and temporary files.

Read the [scorer implementation](../examples/plugins/l2-score-grpc/main.go) and [walkthrough](../examples/plugins/l2-score-grpc/README.md) to see the service registration, catalog, and Admin payloads.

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

## 3. Install and mount a version

Run the plugin on an absolute, version-specific socket in a directory controlled by the deployment operator. Add the installation to a trusted JSON catalog, for example `plugins.json`:

```json
[
  {
    "name": "demo-score",
    "version": "v1",
    "implementationId": "example/l2-score-grpc/1",
    "category": "l2",
    "stages": ["Score"],
    "socket": "/run/inferbraid/plugins/demo-score/v1/score.sock"
  }
]
```

Pass `--plugin-catalog-file /path/to/plugins.json` to Core. For separate CP and DP processes, configure a catalog on the CP and on every DP in the release group. Each DP must be able to connect to the socket in its own catalog. In Docker, mount the catalog and socket directory into the container and use the container's absolute socket path in the catalog. Restrict write access to the catalog and socket directory.

Create the `PluginVersion` draft with `PUT /admin/v1/namespaces/{ns}/plugins/demo-score/versions/v1` using the [Admin REST API](../api/admin/v1/openapi.yaml):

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
