# External L1 Admit (gRPC/UDS)

Third-party pool admission plugin used by InferBraid P-02 / I-03.

## Run

```bash
go run ./examples/plugins/l1-admit-grpc -socket /tmp/inferbraid-l1-admit.sock
```

Register with the gRPC carrier using version-pinned addressing:

```json
{
  "manifest": {
    "name": "context-quota",
    "version": "v1",
    "category": "l1",
    "stages": ["Admit", "RenewLease", "ReleaseLease", "OnFinish"]
  },
  "endpoint": {
    "transport": "uds",
    "address": "/tmp/inferbraid-l1-admit.sock",
    "versionId": "context-quota@v1"
  }
}
```

Does not require Core source changes; the host dials the pinned `versionId`.
