<p align="center">
  <img src="assets/logo/inferbraid-icon.svg" width="88" height="88" alt="InferBraid">
</p>

<h1 align="center">InferBraid</h1>

<p align="center">
  <strong>Switch between self-hosted models and cloud APIs without changing your app.</strong><br>
  An all-in-one open-source AI gateway with pluggable routing, rate limiting, and observability.
</p>

<p align="center">
  <strong>Self-hosted presets</strong> &nbsp; vLLM · SGLang · Custom OpenAI Chat-compatible servers<br>
  <strong>External API presets</strong> &nbsp; OpenAI · DeepSeek · Qwen · Custom OpenAI-compatible APIs
</p>

<p align="center">
  <a href="#run-the-local-demo">Try locally without a GPU</a> ·
  <a href="#dashboard">Dashboard</a> ·
  <a href="#plugins">Plugins</a> ·
  <a href="#architecture">Architecture</a> ·
  <a href="docs/features.md">Feature matrix</a> ·
  <a href="https://github.com/inferbraid/inferbraid/releases">Releases</a> ·
  <a href="README.zh-CN.md">简体中文</a>
</p>

Your app calls `my-chat` through the OpenAI Chat API. InferBraid selects a backend pool and, for self-hosted models, a replica within that pool. Change either routing policy in the Dashboard while your app keeps using the same model name.

**Trying a new model?** Give the `stable` and `canary` pools weights of 90 and 10. Preview the change, publish it, then check which pool served each request. To move traffic back, publish a new revision targeting `stable`.

![Model route editor with my-chat weighted 90 to stable and 10 to canary](assets/dashboard/weights.png)

## Getting started

| Goal | Start here |
| --- | --- |
| Send one request without a GPU or provider account | Run the local demo below. |
| Keep the gateway running and configure a model | Follow the [binary or Docker guide](docs/quickstart.md), then open the [Dashboard](#dashboard). |
| Connect an application | Use the [OpenAI Node SDK example](examples/node/README.md) for JSON, streaming and cancellation. |
| Customize routing | Run the [standalone replica scorer](examples/plugins/l2-score-grpc/README.md) against two mock backends. |

### Run the local demo

Run these commands from the repository root on Linux with [Go 1.26.12](go.mod), Make, Bash, Python 3 and curl.

```bash
make build build-mock
bash ./examples/standalone/run.sh
```

The script starts Core and a mock model on loopback, creates a temporary SQLite database, publishes a route and sends a Chat request with a test key. Look for `admitted=True` and the reply `mock reply from mock-local: standalone hello`. Both processes exit when the demo finishes.

### Call a published model

After publishing `my-chat` with the [deployment guide](docs/quickstart.md), point `chat.example.test` at your local gateway (`127.0.0.1` for the example). The host selects the entry. From the repository root in Bash with Node.js 22 and npm, use the **caller API key** issued for `my-chat`. Keep the Admin token and provider credential out of client code.

```bash
npm ci --prefix examples/node --ignore-scripts --no-audit
export INFERBRAID_BASE_URL=http://chat.example.test:8080/v1
export INFERBRAID_MODEL=my-chat
read -rs -p 'Caller API key: ' caller_key && echo
INFERBRAID_KEY="$caller_key" node examples/node/chat.mjs --stream
unset caller_key
```

The [client](examples/node/chat.mjs) prints the HTTP status and request ID. For streaming, wait for the iterator to finish. A stream can still fail after HTTP 200. Discard incomplete answers and check the request ID before retrying.

## Dashboard

Core embeds the Dashboard. The deployment guide uses `http://127.0.0.1:9090/` for administration and port `8080` for inference.

| Task | What to check |
| --- | --- |
| Add a model | Open **Quick Setup Wizard**. Choose an external HTTPS API or self-hosted replicas. Review the pool, entry and model route before publishing. |
| Change traffic | Save a draft, preview it and publish to a release group. Check convergence and admission. Drafts alone do not affect live requests. |
| Trace a request | Enable built-in telemetry with `--enable-telemetry`, then filter **Request logs** by request ID. Logs show the chosen pool and upstream-reported token counts when available. |

<details>
<summary>View the setup wizard</summary>

![Quick Setup Wizard with external API and self-hosted options](assets/dashboard/setup.png)

</details>

## Plugins

Use built-in policies or run a separate gRPC process over a local Unix socket on Linux. External plugins use the public Protobuf API and can be deployed without rebuilding Core.

| Task | Extension points | Example |
| --- | --- | --- |
| Admit a request | `L1.RequestAdmit` | [Limit requests per minute and concurrency with Redis](examples/plugins/redis-rate-limit/README.md) |
| Choose a pool | `L1.Match`, `L1.Filter`, `L1.Select` | [Filter eligible pools and select one](docs/plugins.md) |
| Choose a replica | `L2.Filter`, `L2.Score`, `L2.Pick` | [Score replicas](examples/plugins/l2-score-grpc/README.md) and [pick an endpoint](examples/plugins/l2-pick-grpc/README.md) |
| Export usage | `Observer.ConsumeEvents` | [Send redacted events asynchronously](examples/plugins/usage-exporter/README.md) |

The deployment operator installs and approves the implementation. In **Plugin center**, check that the version is publishable, then create or review its declaration. Mount that version on the relevant resource, preview and publish. A catalog entry alone does not activate a plugin. See the [plugin guide](docs/plugins.md) for version pinning and upgrades.

<details>
<summary>View the L2 plugin catalog</summary>

![Plugin center distinguishing publishable L2 policies from catalog-only implementations](assets/dashboard/l2.png)

</details>

## Architecture

The control plane compiles configuration into versioned plans. The data plane authenticates each caller and routes requests from its local plan.

1. **L1 selects a pool** for the requested model, for example `stable` or `canary`.
2. **L2 selects a replica** inside a self-hosted pool. External API pools go directly to their configured HTTPS endpoint.

![Control plane, data plane, routing stages and plugin boundaries](assets/architecture.svg)

Start with one process and SQLite. When deployed separately, the control and data planes synchronize over mTLS. See the [architecture guide](docs/architecture.md).

## Choosing a gateway

| If your priority is… | Explore |
| --- | --- |
| Controlling both pool selection and replica scheduling behind a stable model name | [InferBraid routing](docs/architecture.md) |
| Calling multiple providers through an OpenAI-style interface | [LiteLLM](https://docs.litellm.ai/docs/) |
| Managing AI traffic with Envoy and Kubernetes | [Agent Router, originally Envoy AI Gateway](https://theagentrouter.ai/docs/) |

## Current scope

Start with OpenAI Chat JSON and SSE. See the [feature matrix](docs/features.md) for the supported subsets of Responses, Embeddings, Anthropic Messages, Gemini and Rerank. The [offline candidate guide](docs/core-candidate.md) describes the narrower scope of that package.

The examples and screenshots use simulated backends. Real GPU engines, comparative performance, long-running stability and production deployments have not been validated in this round.

[Contributing](CONTRIBUTING.md) · [Issues](https://github.com/inferbraid/inferbraid/issues) · [Report a vulnerability privately](SECURITY.md) · [Apache License 2.0](LICENSE)
