# InferBraid external plugin examples

- [`l2-score-grpc/`](l2-score-grpc/) is a runnable third-party `L2.Score` example
  using the public Protobuf API over a Unix socket. It registers a version,
  publishes an Admin release and verifies endpoint selection through an HTTP
  chat request.
- [`l2-pick-grpc/`](l2-pick-grpc/) is a runnable third-party `L2.Pick` example
  using the public Protobuf API over a Unix socket. It chains with
  `l2-score-grpc` via host-supplied `aggregated_scores`, and also demonstrates
  emitting a versioned `prefill-decode/v1` execution plan.
- [`l1-admit-grpc/`](l1-admit-grpc/) is a legacy JSON-codec gRPC carrier fixture
  for L1 Admit and leases. It is not a public Protobuf plugin example.
- [`l2-score-wasm/`](l2-score-wasm/) generates a WASM carrier test artifact.
  It does not demonstrate publishing a WASM scorer in Core.

Run the Protobuf examples from the repository root:

```bash
./examples/plugins/l2-score-grpc/run.sh
./examples/plugins/l2-pick-grpc/run.sh
```
