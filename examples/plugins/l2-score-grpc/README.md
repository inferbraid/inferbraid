# External L2 Score plugin (Protobuf over a Unix socket)

This example uses only the public [`api/plugin/v1`](../../../api/plugin/v1)
contract and the Go gRPC library. `Describe` identifies the implementation as
`demo-score@v1` with exactly one stage, `Score`. `ValidateConfig` checks the JSON
mount config (`{"preferredId":"preferred"}`); `Score` reads the pinned config
from each `L2DecisionRequest`. It gives the matching candidate a score of `1`
and the other candidates `0`. If the preferred ID is absent, all candidates
score `0`. The plugin does not create endpoints or send requests to them.

## Run the full example

From the repository root on Linux, with the Go toolchain from `go.mod`, Bash,
Python 3 and curl:

```bash
./examples/plugins/l2-score-grpc/run.sh
```

The script builds into a temporary directory, starts Core in merged mode with
SQLite, starts the external plugin and two loopback OpenAI mock servers, and
writes `PluginVersion`, `BackendPool`, `Entry`, and `ModelRoute` drafts through
the Admin API. It previews and publishes those revisions, waits for the data
plane to apply the release and admit traffic, then sends a chat request through
the gateway. The script checks the completion ID against the `preferred` mock
instance, prints the JSON response and `Selected endpoint: preferred`, and
cleans up its processes and temporary files.

## Register the plugin in a local deployment

Run the plugin with `--socket` set to an absolute, version-specific path in a
trusted directory. For example, the corresponding trusted catalog contains:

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

For isolated development, start Core with `--development-plugins --plugin-catalog-file /path/to/plugins.json`. In a split
deployment, configure a catalog on both the control plane (compilation) and
every data plane in the release group (preparation and execution). The catalog
identity must match the plugin's `Describe` response. Every data plane must
be able to reach the version's Unix socket at its catalog path. Keep catalogs
and socket directories under trusted deployment control, with write access
restricted to trusted principals. Give the data plane permission to connect;
a `PluginVersion` draft cannot supply or override the socket path.

Create `demo-score@v1` with the same category, carrier (`grpc`),
implementation ID and stage through the Admin API, then add its score mount
to a `self_hosted` pool:

```json
{
  "l2Pipeline": {
    "score": [
      {"active": "demo-score@v1", "config": {"preferredId": "preferred"}}
    ]
  }
}
```

See [`run.sh`](run.sh) for the full requests and explicit release selections.
This walkthrough exercises only `L2.Score` over Protobuf/UDS, not WASM,
the legacy JSON L1 Admit fixture, or TCP transport.
