# InferBraid external plugin examples (P-02)

| Example | Carrier | Stage | Purpose |
| --- | --- | --- | --- |
| `l1-admit-grpc/` | gRPC/UDS | L1 Admit + leases | Third-party pool admission with idempotent leases |
| `l2-score-wasm/` | WASM (wazero) | L2 Score | Artifact digest + sandboxed batch scoring mount |

These examples run against the carriers under `internal/plugins/runtime/{grpc,wasm,cel}`
without modifying Core control/dataplane packages. I-03 wires carriers into the
`tests/e2e/full` release/shadow/rollback path (builtin + CEL/gRPC/WASM shadow
score mounts). Gateway API / EPP remain deferred and are not required to run
these examples.
