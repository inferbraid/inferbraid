# Configurable standalone gateway

This example starts InferBraid without `--upstream`, writes declarations through
Admin, previews and publishes them, waits for the merged data plane to become
applied and admitted, and sends one configured Chat request.

It uses:

- a temporary SQLite database;
- randomly allocated loopback listeners;
- the fake caller key `standalone-fake-key`;
- the local `mockopenai` backend.

From the repository root:

```bash
make build build-mock
bash ./examples/standalone/run.sh
```

The script prints the InferBraid version, temporary directory, listener
addresses, release progress, and the upstream mock instance ID. It enables
`--allow-loopback` only for this local example. Press `Ctrl-C` to stop early;
otherwise the script cleans up both processes and its temporary directory after
the request completes.

The request path is the configured gateway path. The process is not started
with the isolated `--upstream` demo option.
