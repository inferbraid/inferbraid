# Contributing to InferBraid

## Development setup

- Go 1.26.0
- `make`
- golangci-lint 2.13.2
- Node.js 22 and npm for Dashboard work
- Docker for building or verifying the Core image

```bash
make check
make build
```

`make check` and `make ci` are read-only gates. They verify the pinned toolchain,
formatting, module metadata, `go vet`, lint, tests, and the independent Operator
gate. Neither target runs `go fmt` or `go mod tidy`; use the explicit `make fmt`
and `make tidy` targets when updating sources or dependencies.

## API and generated artifacts

The API gate requires these exact versions:

- Buf 1.47.2
- protoc-gen-go 1.36.10
- protoc-gen-go-grpc 1.5.1

Install them outside the repository module:

```bash
go install github.com/bufbuild/buf/cmd/buf@v1.47.2
go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.10
go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.5.1
make check-api
```

`make check-api` fails when a required tool is missing or has the wrong version.
It runs `buf lint` and generates Protobuf output twice in temporary directories
to prove deterministic generation. The lint policy keeps five documented naming
exceptions for the existing public wire layout; changing those schemas requires
a versioned API migration. Set a common Git baseline to enable the breaking-change
check locally:

```bash
BUF_BREAKING_AGAINST='.git#branch=origin/main,subdir=api' make check-api
```

Without that variable, only the compatibility comparison is explicitly skipped;
lint and reproducibility still run. Pull-request CI always configures the target
branch as the compatibility baseline. `make generate` intentionally writes the
generated output under `api/gen/go`.

Build a reproducible Core release artifact, checksum, and build metadata with:

```bash
make artifacts-core VERSION=dev
make artifacts-image VERSION=dev          # requires Docker
make render-core-deploy VERSION=dev OUTPUT_DIR=dist/core-deploy
```

`make artifacts` builds Core only. `make artifacts-all` additionally invokes
the independent Operator artifacts target and **fails** when that target is
absent; do not replace it with a skip. Operator follows its own release flow.

## Test entry points and external dependencies

- `make test-contract` and `make test-e2e` run now with local temporary state
  and mock services.
- `make race` runs the full Go suite with the race detector.
- `make test-store` will require real SQLite, PostgreSQL, and MySQL services.
- `make test-integration` will require separate Core processes, mTLS fixtures,
  shared Store services, and mock model servers.
- `make test-compat` will require old/new SDK, host, plan, and plugin artifacts.
- `make test-operator` will require the independent Operator module and envtest.
- `make test-k8s-e2e` will require envtest plus kind or an equivalent isolated
  Kubernetes cluster.
- `make test-dashboard` will require the Dashboard Node.js toolchain. CI also
  runs `npm run lint`, `npm run build`, and `git diff --check`.
- `make test-upgrade` runs the upgrade suite. `make test-upgrade-required`
  requires the local drain and PostgreSQL recovery tests to pass without
  skips. The external L7 HTTP/2 test runs as a separate required step in
  `scripts/verify-production-candidate.sh`.
- `make test-store-pg` and `make test-integration-pg` require
  `INFERBRAID_TEST_POSTGRES_DSN`. The latter runs two CPs and two DPs over mTLS
  with a real PostgreSQL Store and asserts the reported driver.
- `make test-perf` runs the local Mock baseline under `tests/perf/` and writes
  `tests/perf/out/PERF_REPORT.md`. See the [benchmark instructions](tests/perf/README.md)
  for tunables. Use [the architecture overview](docs/architecture.md) for the
  scope covered by the public examples.
- `scripts/verify-production-candidate.sh` implements `production-gate-v1` and
  requires real model, PostgreSQL, L7, threshold config, and report evidence.
  Missing dependency, skip, placeholder, or failed threshold is a failure.

Optional suites print `SKIP` when their implementation is absent. Required
gates do not: once a path and dependency are declared, missing tools, skipped
tests, and zero-test runs are failures.

## Compatibility policy

- Wire schemas and generated code are pinned to Buf 1.47.2,
  protoc-gen-go 1.36.10, and protoc-gen-go-grpc 1.5.1. Breaking changes require
  a versioned API migration; removed Protobuf fields must be reserved.
- Public Go SPI lives in `sdk/go`. Keep compatible behavior within a major
  version and move breaking changes to a new module path or major version.
- Plan, declaration, credential, and plugin versions referenced by a candidate,
  live revision, drain, or rollback window cannot be deleted or repointed.
  Changing content requires a new version.
- Store schema changes follow expand → migrate → contract. Contract only after
  the rollback window and after old CP binaries are offline.
- Consult the [architecture overview](docs/architecture.md) and
  [plugin guide](docs/plugins.md) for the supported configuration surface.
  A field that is parsed but not executed is not a supported capability.

## Scope notes

- The [Operator](operator/) is an independent module; do not add `client-go` to Core.
- Prefer extending `sdk/go` contracts before inventing internal-only plugin APIs.
- Keep Store access inside the control plane.

## Pull requests

1. Run `make check` and `make ci` locally.
2. Run `make check-api` for schema or generated-artifact changes.
3. Run the relevant external-dependency suite when the change affects it.
4. Include tests for new packages.
5. Do not claim untested protocol carriers or Store drivers as supported.
