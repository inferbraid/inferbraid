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

## Production candidate workload

The [production gate](../../scripts/verify-production-candidate.sh) reads the
workload and limits from `INFERBRAID_PERF_GATE_FILE`; independent window, token
length, and concurrency environment variables do not override the config.
The [example](testdata/production_gate.example.json) is a template, not an SLO.

- Set `requestRateRps` to the required arrival rate, `windowSeconds` to the
  measurement duration, and `concurrency` to the maximum in-flight requests.
  The run fails if the client cannot send the scheduled requests within that
  window and concurrency limit.
- `longStreamShare` is a fraction in `(0, 1]`. The number of arrivals is
  rounded up, and the number of streaming arrivals is rounded down. The
  workload must schedule at least one stream. Input lengths are prompt-size
  hints, not tokenizer measurements; output lengths are requested token caps.
- The gate runs the verified release binary and writes fresh, version-matched
  model and recovery evidence under `tests/perf/out/` and `tests/upgrade/out/`.
  The PostgreSQL RTO/RPO results apply to the tested withdrawal Store reopen,
  not to database failover, backup restore, or regional recovery.
