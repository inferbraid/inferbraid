<p align="center">
  <img src="assets/logo/inferbraid-icon.svg" width="100" height="100" alt="InferBraid Logo">
</p>

<h1 align="center">InferBraid</h1>

<p align="center"><strong>A pluggable AI inference gateway with two-level routing.</strong></p>

<p align="center">
  <a href="#overview">Overview</a> ·
  <a href="#key-features">Key Features</a> ·
  <a href="#architecture">Architecture</a> ·
  <a href="#getting-started">Getting Started</a> ·
  <a href="#dashboard">Dashboard</a> ·
  <a href="docs/features.md">Features &amp; Roadmap</a> ·
  <a href="https://github.com/inferbraid/inferbraid/releases">Releases</a> ·
  <a href="README.zh-CN.md">简体中文</a>
</p>

## Overview

InferBraid is an open-source AI inference gateway for self-hosted replicas and external model APIs. Clients send OpenAI Chat requests using a stable model name. Operators can shift traffic between pools, change the upstream model, or publish a new scheduling policy without changing client code.

## Key Features

- **Designed for full pluggability.** Typed stages separate protocol handling, authentication, routing, and other policies from host-owned safety checks. Today, third-party plugins can implement L1 `Match` / `Filter` and L2 `Filter` / `Score` / `Pick` using public Protobuf over a Unix socket, with no gateway rebuild.
- **Two-level routing.** L1 selects a service pool; L2 selects a replica inside a self-hosted pool. External API pools skip L2.
- **Versioned releases.** Save drafts, preview changes, and publish through the Dashboard, CLI, or Admin REST API. A candidate that fails preparation does not replace the active plan.
- **JSON and streaming.** Use the same Chat endpoint for JSON responses and Server-Sent Events (SSE).
- **Separate credentials.** Admin tokens, caller API keys, and upstream credentials serve different roles. The gateway does not forward the caller's key to the model provider.

## Architecture

![InferBraid architecture: versioned releases, two-level routing, and external decision plugins](assets/architecture.svg)

- **Control plane:** Owns configuration and the Store, compiles immutable plans, and coordinates releases.
- **Data plane:** Authenticates callers, selects a pool and, where applicable, a replica, then sends the request to an authorized backend. It runs from a local plan without contacting the control plane for each request.
- **Plugin runtime:** Loads pinned implementations during preparation and exposes only the inputs a stage needs. The host validates routing decisions before forwarding a request.

Run both planes in one process or split them into separate processes using mTLS for control sync. The [architecture guide](docs/architecture.md) covers component responsibilities, resource definitions, release and request paths, and developer integration points.

## Getting Started

1. **Deploy Core.** Follow the [binary or Docker quickstart](docs/quickstart.md) to start the gateway, open the embedded Dashboard, and publish your first model.
2. **Try the gateway without a model server.** Run the example below. It publishes a plan and sends a Chat request to a local mock model.
3. **Write a plugin.** Follow the [plugin development guide](docs/plugins.md) and run the [L2 scorer example](examples/plugins/l2-score-grpc/README.md) to see the gateway select the `preferred` replica.

Run the mock example from the repository root on Linux with the Go toolchain from `go.mod`, Make, Bash, Python 3, and curl:

```bash
make build build-mock
bash ./examples/standalone/run.sh
```

## Dashboard

The Core binary and Docker image ship with an embedded Admin Dashboard. Open it on the Admin listener (`http://127.0.0.1:9090/` in the [quickstart](docs/quickstart.md)); there is no separate frontend to deploy. Use it to manage caller keys, configure entries, model routes and backend pools, and preview and publish configuration changes.

![InferBraid Dashboard plugin catalog showing stages and publishability](assets/dashboard/plugin-catalog.jpg)

The plugin catalog distinguishes versions available for publishing from registered-only implementations.

<details>
<summary>More Dashboard screenshots</summary>

**Caller API keys:** manage inbound credentials and review entry and model scopes.

![Caller API keys and their scopes](assets/dashboard/caller-api-keys.jpg)

**Entries:** configure the gateway's request entry points.

![Dashboard Entries page showing a configured Chat entry](assets/dashboard/entries.jpg)

**Backend pools:** configure the upstream and choose filter, score, and pick stages for a self-hosted pool.

![New self-hosted backend pool form showing the L2 pipeline editor](assets/dashboard/backend-pool.jpg)

</details>

## Current Scope

Start with single-node SQLite, static backends, OpenAI Chat JSON/SSE, and the five external routing stages above. Split CP/DP with PostgreSQL has its own integration gate. See the [feature matrix and roadmap](docs/features.md) for what is implemented, experimental, or planned, and for the checks to run before a production rollout. Mock-backed tests do not establish compatibility with a specific inference engine or a production SLO.

## Contribute

Read [CONTRIBUTING](CONTRIBUTING.md) for the development setup and test commands. Use [GitHub Issues](https://github.com/inferbraid/inferbraid/issues) for bugs and feature proposals. Report vulnerabilities privately as described in the [security policy](SECURITY.md).

## License

[Apache License 2.0](LICENSE)
