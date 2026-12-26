# Contributing to InferBraid

## Development setup

- Go 1.26.12
- `make`
- golangci-lint 2.13.2
- The pinned [API tools](#api-and-generated-artifacts) for `make check`
- Node.js 22 and npm for Dashboard work. Dashboard installs use the official registry at `https://registry.npmjs.org/`, pinned by `dashboard/.npmrc`.
- Docker for building or verifying the Core image

```bash
make check
make build
```

`make check` and `make ci` are read-only gates. They verify the pinned toolchain,
formatting, module metadata, `go vet`, lint, tests, and the independent Operator
gate. The test suite includes the contract tests. `make check` also runs
`make check-api`; CI runs that target in the separate API job. Neither target
runs `go fmt` or `go mod tidy`; use the explicit `make fmt` and `make tidy`
targets when updating sources or dependencies.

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
make test-contract
```

`make check-api` fails when a required tool is missing or has the wrong version.
It runs `buf lint`, generates Protobuf output twice in temporary directories,
and compares it with `api/gen` and the public plugin bindings. Generated plugin
Go is published only as `github.com/inferbraid/inferbraid/api/plugin/v1`.
`api/gen/go/plugin` is not checked in, so a program cannot import a second
copy of the same descriptor. The lint policy
keeps five documented naming exceptions for the existing wire layout; breaking
changes require a versioned API migration. `make test-contract` also validates
the live [Admin REST OpenAPI](api/admin/v1/openapi.yaml), [execution-plan JSON](api/plan/v1/),
and [control sync HTTP wire contract](api/sync/v1/). The frozen v1 descriptor
is always checked, including when a pull request targets an empty branch or
there is no previous release tag. Optionally compare another baseline that
contains schemas:

```bash
BUF_BREAKING_AGAINST='.git#branch=origin/main,subdir=api' make check-api
```

Pull-request CI adds the exact target commit when it contains Protobuf schemas.
The [frozen descriptor](scripts/api-v1.baseline.binpb) was generated from the
schemas at `4e08da9` using the pinned `buf build api --as-file-descriptor-set
-o scripts/api-v1.baseline.binpb`. It is compatibility input, not a binding
that should be refreshed when adding fields. `make generate` writes generated
bindings under `api/gen/go`, copies the plugin bindings into `api/plugin/v1`,
and removes the duplicate plugin package.

After reviewing any generated plugin binding changes, refresh both scaffold
pins from the repository root and run the read-only verification. It builds
a temporary scaffold and checks its copies against the regenerated files.
Use `shasum -a 256` if `sha256sum` is unavailable.

```bash
sha256sum api/plugin/v1/plugin.pb.go api/plugin/v1/plugin_grpc.pb.go > scripts/plugin-template/api.sha256
make check-generated
```

## Public Core releases

Only a new, unforced `vMAJOR.MINOR.PATCH` tag enters the existing owner-operated
publication path. Other `v*` tags run read-only checks. See the
[manual prerelease drill](docs/prerelease.md) for packaging and replay checks.

The tag-triggered release runs `make ci`, `make check-api`, `make test-contract`,
the Dashboard test, lint, and build steps, and the PostgreSQL storage, split
deployment, and recovery gates. The Protobuf comparison searches the tagged
commit's ancestry across all merge parents. It excludes the current tag and
other tags on the same commit, so aliases cannot bypass a check against the
preceding reachable release on a distinct commit. The workflow smoke-tests the
packaged binary before publishing and verifies anonymous downloads and the
digest-addressed image afterward. This gate releases **public Core artifacts**;
it does not certify production, external model compatibility, or an SLO.
Production-candidate verification uses the separate checks below.

Build a reproducible Core release artifact, checksum, and build metadata with:

```bash
(cd dashboard && npm ci && npm run build)
make artifacts-core VERSION=dev
VERSION=dev INFERBRAID_PUBLIC_DRILL_ARTIFACT_DIR=dist ./scripts/verify-public-release.sh
make artifacts-image VERSION=dev          # requires Docker
make render-core-deploy VERSION=dev OUTPUT_DIR=dist/core-deploy
```

The local artifact drill uses Python 3 and curl to exercise the packaged binary,
embedded Dashboard, and JSON/SSE completions with a loopback mock. It does not
download artifacts or require Docker.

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
- `make test-operator` runs the independent Operator module. It is part of
  `make ci`. The Operator module is a preview: Core tag releases do not publish
  it, and `operator/go.mod` is not a released module version.
- `make test-k8s-e2e` is an opt-in real-cluster preview. It is not part of
  `make ci` or the Core tag release. A plain `go test ./tests/k8s-e2e` skips it.
- `make test-dashboard` will require the Dashboard Node.js toolchain. CI also
  runs `npm run lint`, `npm run build`, and `git diff --check`.
- `make test-upgrade` runs the upgrade suite. `make test-upgrade-required`
  requires the local drain and PostgreSQL recovery tests to pass without
  skips using an ordinary disposable PostgreSQL DSN. The separate required
  [backup gate](tests/upgrade/backup.md), `make test-backup-required`, starts
  its own local PostgreSQL 16 container. The external L7 HTTP/2 test runs as a separate required step in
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
2. Use `make check-api` and `make test-contract` to iterate on contract changes.
3. Run the relevant external-dependency suite when the change affects it.
4. Include tests for new packages.
5. Do not claim untested protocol carriers or Store drivers as supported.
