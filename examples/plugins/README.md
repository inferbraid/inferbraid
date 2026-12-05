# InferBraid external plugin examples

- [`l2-score-grpc/`](l2-score-grpc/) is a runnable third-party `L2.Score` example
  using the public Protobuf API over a Unix socket. It registers a version,
  publishes an Admin release and verifies endpoint selection through an HTTP
  chat request.
- [`l1-admit-grpc/`](l1-admit-grpc/) is a legacy JSON-codec gRPC carrier fixture
  for L1 Admit and leases. It is not a public Protobuf plugin example.
- [`l2-score-wasm/`](l2-score-wasm/) generates a WASM carrier test artifact.
  It does not demonstrate publishing a WASM scorer in Core.

Run the Protobuf example from the repository root:

```bash
./examples/plugins/l2-score-grpc/run.sh
```
