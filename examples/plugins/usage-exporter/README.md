# usage-exporter (external Observer)

An independent Go module implementing the external `Observer.ConsumeEvents`
stage over the public `inferbraid.plugin.v1` Protobuf contract on a Unix
socket. It writes one versioned, redacted record per event and depends only
on the public API module — never on Core internals.

## What it proves

- Each logical request produces one terminal event with a distinct event id;
  attempt events carry their own attempt id.
- Events carry a versioned usage field: upstream-reported counts stay distinct
  from missing, partial, zero, and not-applicable states.
- Only allowlisted fields cross the boundary: no raw body, credential, or
  arbitrary caller attrs.
- An `EventAck` is validated: counts must be non-negative and sum to the batch
  size. The host marks invalid/unknown acks and never replays in v1, so there
  is no duplicate inference.
- Delivery is asynchronous and bounded by the host; a slow observer cannot
  block inference or grow memory without limit.

## Build and test

```bash
cd examples/plugins/usage-exporter
go test ./...
```

## Run with the gateway

```bash
# Terminal 1: the plugin process
runtime="$(mktemp -d /tmp/ib-plugin.XXXXXX)"
go build -o "${runtime}/usage-exporter" .
"${runtime}/usage-exporter" --socket "${runtime}/plugin.sock" --sink "${runtime}/usage.jsonl" --max-batch 128

# Terminal 2: use --development-plugins --plugin-catalog-file in isolated development,
# declare an observer@grpc PluginVersion, and mount it on an Entry's
# observerPlugins. Publish a release and send chat / SSE requests.
# The host dials the Unix socket with SO_PEERCRED verification (Linux).
```

Replace `/path/to/private/runtime` with the actual value of `$runtime` in the catalog and mount configuration:

```json
[
  {"name":"usage-exporter","version":"v1","implementationId":"example/usage-exporter/1",
   "category":"observer","stages":["ConsumeEvents"],"socket":"/path/to/private/runtime/plugin.sock"}
]
```

One process owns one sink and batch limit. `ConsumeEvents` has no per-mount
configuration on the wire, so `ValidateConfig` requires a non-empty mount
config matching the process flags exactly (otherwise it rejects the mount):

```json
{"sink":"/path/to/private/runtime/usage.jsonl","maxBatch":128}
```

`sink` is `stdout` or an absolute file path; `maxBatch` is 1..128 and bounds
each `ConsumeEvents` batch. Pricing and billing are left to downstream
consumers of the exported records.

Use a fresh, owner-only runtime directory for each process. Supply its
absolute socket path to both the plugin and the gateway catalog. Binding
fails if the path already exists, including a stale socket. The plugin never
unlinks the path, even on graceful shutdown. The launcher should retire its
private directory only after all users have stopped. Never reuse a live path.
