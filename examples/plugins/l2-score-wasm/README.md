# L2 Score carrier fixture (WASM)

Produces an `inferbraid.wasm.v1` test artifact for the internal wazero carrier.
This fixture does not register or publish an external WASM scorer in Core.
For a complete gateway release, see the
[`l2-score-grpc` Protobuf example](../l2-score-grpc/).

## Run

```bash
dir="$(mktemp -d)"
go run ./examples/plugins/l2-score-wasm "${dir}"
```

The command prints the test carrier's config JSON (artifact path and digest).
The module returns an empty score list, which represents missing scores, not
zero scores.
