# InferBraid repository instructions

These rules apply throughout the repository. Start with the [public architecture guide](docs/architecture.md) and [contribution guide](CONTRIBUTING.md). Use the public contracts under `api/` and `sdk/go/` for exact behavior. The optional `docs/private/` archive is local-only; public links, builds, tests, and release workflows must work without it.

## Code and repository conventions

- Use English for source identifiers, comments, GoDoc, developer-facing logs and errors, CLI help, API descriptions, and canonical public documentation. Use `.zh-CN.md` for Simplified Chinese editions. Keep commands, documented behavior, and support boundaries aligned between editions. Preserve user input, localization fixtures, and external protocol fields as required.
- Use idiomatic, `gofmt`-formatted Go and the toolchain declared in `go.mod`. Pass `context.Context` through I/O and request-scoped work. Wrap errors with useful context, preserve causes with `%w`, and use `errors.Is` / `errors.As` when inspecting them.
- Keep changes focused. Prefer existing interfaces and the standard library when they fit. Keep `cmd/` focused on process wiring, implementation in `internal/`, public wire schemas in `api/`, and public Go SPI in `sdk/go/`. Public packages must not import `internal/`.
- Never commit real credentials, private service addresses, production payloads, or organization-specific deployment details. Use reserved example domains, fake credentials, and local mock backends.

## Architecture boundaries

- The control plane owns declarations, compilation, releases, and the authoritative Store. The data plane runs inference from local execution plans and runtime views; it must not access the configuration Store or Kubernetes, or depend on the control plane for each request. Preserve this boundary in single-process mode.
- Use `namespace` for resource identity and authorization, and `releaseGroup` for runtime membership and rollout. Keep caller identity in `subject` and trusted `attrs`; do not introduce a core `Tenant` resource. Use `inferbraid.com` for InferBraid-owned Kubernetes API groups and qualified names.
- L1 selects a service pool; L2 selects an endpoint or execution plan within that pool. External API pools skip L2; local L2 and delegated EPP scheduling are mutually exclusive. Keep vendor-specific encoding and decoding in protocol adapters, not in the kernel or routing algorithms.
- Keep Kubernetes dependencies, including `client-go`, out of the Core module. The independent Operator module and other management clients use the Admin API, not Core internals or direct Store access. Operator support and release claims are separate from Core.
- Core usage reflects only Token counts reported by the upstream. Preserve zero, partial, missing, and not-applicable distinctions; estimates are for scheduling/admission only. Publish redacted, bounded, asynchronous observation events. Pricing, charging, billing, and durable billing delivery belong in plugins or downstream systems.

## Releases, plugins, and request safety

- Keep draft, prepare, commit, apply, admission, and convergence distinct. Compile immutable, versioned plans and fix their dependency versions before activation. Validate release gates and current session generations against authoritative state. Rollback is a new revision and must not undo revocations.
- Pin the plan and plugin implementations for the lifetime of a request. Keep old instances available for in-flight work and lease cleanup. A lost session or a readiness change alone is not proof of traffic isolation or completed drain.
- Keep built-in and external plugins aligned on stage semantics, with carrier-specific permissions. Pass only the fields each stage needs. Keep public API/SPI changes backward compatible within a version, reserve removed Protobuf fields, and reject unsupported required capabilities.
- Authenticate and authorize before scheduling. `RequestAdmit` runs once per logical request; pool and endpoint leases have separate scopes. Recheck candidate identity, capability, and target authorization in the host. A plugin result cannot widen the authorized set, and required authentication, authorization, or admission must not fall open.
- Send inference requests only through host-controlled transport to authorized targets. Inject upstream credentials only after target validation and never forward the caller's authentication token. Preserve bounded buffering, backpressure, and cancellation. Do not retry after downstream commitment; treat uncertain sends as possibly sent and never replay by default.

## Verification and documentation

- Add unit or contract tests for changed behavior and negative cases. When behavior is exposed end to end, test the real gateway path with local mock model servers; assert both the response and side effects such as zero upstream calls on rejection or no duplicate inference on failure. The `--upstream` demo does not validate the plugin or release pipeline.
- Run `make check` for Go changes, `make test-e2e` for gateway behavior changes, and `make race` for concurrency, lifecycle, or cancellation changes. For schema changes, run the applicable schema validation and generation checks; report any skipped checks.
- Keep public schemas, runnable examples, and the [feature matrix](docs/features.md) aligned. Label design-only features and illustrative examples. A public release or mock-backed test is not [production acceptance](docs/features.md#production-acceptance); record evidence for the topology being supported.
