# External L2 Pick plugin (Protobuf over a Unix socket)

This example uses only the public [`api/plugin/v1`](../../../api/plugin/v1)
contract and the Go gRPC library. `Describe` identifies the implementation as
`demo-pick@v1` with stage `Pick`. `ValidateConfig` checks the JSON mount config
and `Pick` reads the pinned config from each `L2DecisionRequest`.

It supports two modes:

1. **Single-endpoint mode (`"mode": "single"`, default)**: chooses the
   highest-scoring candidate from host-supplied `aggregated_scores` (falling
   back to `fallbackId` or the first candidate) and lets Core execute the
   default `http-single-endpoint/v1` transport path.
2. **Prefill/Decode plan mode (`"mode": "prefill-decode"`)**: selects distinct
   `prefill` and `decode` endpoints from the pool's candidates (by `pd_role`
   attribute or explicit IDs, ranked by `aggregated_scores`) and emits a
   versioned `prefill-decode/v1` execution plan JSON payload.

`L2.Pick` is always fail-closed (`failurePolicy: skip` is rejected). The host
revalidates every endpoint ID, generation, and execution plan before dialing.
Emitting `prefill-decode/v1` requires a matching host `PlanExecutor` and engine
dialect registration; without one, the gateway fails closed with HTTP `503`
(`plan_executor_unconfigured`) and zero upstream calls.

## Run the full example (`L2.Score` -> `L2.Pick`)

From the repository root on Linux, with the Go toolchain from `go.mod`, Bash,
Python 3, and curl:

```bash
./examples/plugins/l2-pick-grpc/run.sh
```

The script builds Core, `mockopenai`, `l2-score-grpc`, and `l2-pick-grpc` into
a temporary directory, mounts `demo-score@v1` in `l2Pipeline.score` and
`demo-pick@v1` in `l2Pipeline.pick`, publishes a release through the Admin API,
and sends a real chat completion request. Even though `demo-pick@v1` configures
`fallbackId: "first"`, `demo-score@v1` scores `preferred` higher and the host
passes `aggregated_scores` into `demo-pick@v1`, routing the request to
`preferred`.

## Mount config examples

### Single-endpoint mode (chains with `L2.Score`)

```json
{
  "l2Pipeline": {
    "score": [
      {"active": "demo-score@v1", "config": {"preferredId": "preferred"}}
    ],
    "pick": [
      {"active": "demo-pick@v1", "config": {"mode": "single", "fallbackId": "first"}}
    ]
  }
}
```

### Prefill/Decode plan mode (requires a registered host `PlanExecutor`)

```json
{
  "l2Pipeline": {
    "pick": [
      {
        "active": "demo-pick@v1",
        "config": {
          "mode": "prefill-decode",
          "engineProtocol": "mock-pd/v1",
          "roleAttr": "pd_role",
          "prefillRole": "prefill",
          "decodeRole": "decode"
        }
      }
    ]
  }
}
```

Or bind explicit pool endpoint IDs with `"prefillId"` and `"decodeId"`. Both
endpoints must belong to the same granted pool, carry matching generations, and
be distinct.
