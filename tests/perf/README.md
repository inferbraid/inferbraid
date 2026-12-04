# InferBraid performance baseline (R-02)

Repeatable local measurements on Mock backends. Numbers are **only** valid for
the machine and load parameters recorded in the generated report. They are not
production SLOs.

## Run

```bash
make test-perf
# equivalent:
go test -count=1 ./tests/perf/...
```

Report artifacts (regenerated each run):

- `tests/perf/out/PERF_REPORT.md`
- `tests/perf/out/PERF_REPORT.json`

## Tunables

| Env | Default | Meaning |
| --- | --- | --- |
| `INFERBRAID_PERF_REQUESTS` | `40` | Requests per HTTP scenario |
| `INFERBRAID_PERF_CONCURRENCY` | `8` | Concurrent clients |
| `INFERBRAID_PERF_CARRIER_ITERS` | `200` | WASM / external RPC Score iterations |
| `INFERBRAID_PERF_REPORT_DIR` | `tests/perf/out` | Output directory |

Same host, concurrency, TLS-off loopback HTTP (or h2c where noted), and
connection reuse via a shared `http.Client` Transport.

## Scenarios

| ID | Path | Evidence class |
| --- | --- | --- |
| `mock_direct` | Client → Mock OpenAI | Mock only |
| `pure_proxy` | Client → `serve --upstream` → Mock | Mock + demo proxy |
| `default_l1_l2` | Admin publish → weighted L1 + multi-endpoint L2 filter → Mock | Mock + configured Core |
| `wasm_score` | Host Score via wazero fixture | Carrier microbench (not full gateway HTTP) |
| `external_rpc_score` | Host Score via gRPC/UDS fixture | Carrier microbench (not full gateway HTTP) |
| `mixed_pressure` | Dynamic endpoints, slow client, failover, long stream, hot switch | Mock + configured Core + drain fixture |
| `renewal_lead` | RefreshAhead vs renew tail + switch retry + margin | Unit/virtual clock (discovery planner) |

## Honesty rules

- Gateway API / EPP: **deferred / unsupported** (O-03).
- Do not copy report numbers into README as supported production latency.
- Real-model and shared-Store evidence remain separate rows in
  [docs/inferbraid-support-matrix.md](../../docs/inferbraid-support-matrix.md).
