# Legacy L1 Admit carrier fixture (JSON over gRPC/UDS)

This fixture uses Core's internal JSON codec to exercise pool admission and
lease contracts. It is not a public `api/plugin/v1` Protobuf service and is
not loadable through `--plugin-catalog-file`. For the runnable third-party
Protobuf walkthrough, see [`l2-score-grpc`](../l2-score-grpc/).

## Start the fixture

```bash
dir="$(mktemp -d)"
go run ./examples/plugins/l1-admit-grpc -socket "${dir}/fixture.sock"
```

This starts the fixture server only; it does not register or publish a plugin
in Core. Remove the temporary directory after stopping the server.
