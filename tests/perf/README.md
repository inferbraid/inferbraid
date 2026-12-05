# Local performance benchmarks

Run `make test-perf` from the repository root. The suite measures mock model
backends and writes `PERF_REPORT.md` and `PERF_REPORT.json` under
`tests/perf/out/`. Results describe the machine and workload recorded in the
report. They are not production SLOs.

| Environment variable | Default | Meaning |
| --- | --- | --- |
| `INFERBRAID_PERF_REQUESTS` | `40` | Requests per HTTP scenario |
| `INFERBRAID_PERF_CONCURRENCY` | `8` | Concurrent clients |
| `INFERBRAID_PERF_CARRIER_ITERS` | `200` | Iterations per carrier microbenchmark |
| `INFERBRAID_PERF_REPORT_DIR` | `tests/perf/out` | Report directory |

The suite compares direct mock calls, the `--upstream` demo, the configured
L1/L2 gateway, and mixed load with long streams. Carrier microbenchmarks test
specific plugin calls in isolation; a passing result does not mean that
carrier can be published in Core. See the [architecture overview](../../docs/architecture.md)
and [plugin guide](../../docs/plugins.md) for the public gateway paths.
