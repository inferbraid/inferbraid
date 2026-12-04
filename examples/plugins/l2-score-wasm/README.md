# External L2 Score (WASM)

Produces a sandboxed `inferbraid.wasm.v1` scorer artifact for the wazero carrier.

## Run

```bash
go run ./examples/plugins/l2-score-wasm /tmp
```

Stdout is the WASM carrier config JSON (artifact path + digest). Register with
`runtime.RegisterWASM` — no Core source changes required.

The fixture module returns *missing* scores (empty list), demonstrating that
missing ≠ zero for host validation. Replace with a TinyGo guest for real
batch scoring in I-03.
