# Contributing to InferBraid

## Development setup

- Go 1.26.0
- `make`
- golangci-lint 2.13.2

```bash
make check
make build
```

`make check` and `make ci` are read-only gates. They verify the pinned toolchain,
formatting, module metadata, `go vet`, lint, tests, and the independent Operator
gate. The Operator gate prints an explicit skip until O-01 adds its module.
Neither target runs `go fmt` or `go mod tidy`; use those commands deliberately
when updating sources or dependencies (`make fmt` and `make tidy` are the
explicit mutating targets).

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
```

Operator artifacts print an explicit skip until O-01 supplies an Operator
Makefile.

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
- `make test-dashboard` will require the Dashboard Node.js toolchain.
- `make test-upgrade` will require real L7 traffic, HTTP/2, and shared Store
  services.
- `make test-perf` runs the local Mock baseline under `tests/perf/` and writes
  `tests/perf/out/PERF_REPORT.md`. Tunables and honesty rules are in
  `tests/perf/README.md`. Do not promote unmeasured numbers into supported
  production claims; see `docs/inferbraid-support-matrix.md`.

Targets whose implementation has not landed print `SKIP` with the expected path.
Once that path exists, a test failure or missing external dependency is a real
failure and is not converted into a pass.

## Scope notes

- Operator is deferred; do not add `client-go` to the core module.
- Prefer extending `sdk/go` contracts before inventing internal-only plugin APIs.
- Keep Store access inside the control plane.

## Pull requests

1. Run `make check` and `make ci` locally.
2. Run `make check-api` for schema or generated-artifact changes.
3. Run the relevant external-dependency suite when the change affects it.
4. Include tests for new packages.
5. Do not claim untested protocol carriers or Store drivers as supported.
