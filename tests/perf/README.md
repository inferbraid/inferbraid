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

## Alpha.2 measurement checks

The default mock run is a closed-loop smoke test. Every planned HTTP request
and carrier iteration must succeed. A completed run alone establishes neither
an error budget nor a ranking. Linux A/A calibration, paired runs, independent
anchors and signed thresholds belong to P1.

The paced candidate run assigns each slot to the half-open arrival window
by its planned offset. The concurrency limit drops individual arrivals as
failures. Dispatch stops at the window end. Started requests drain with the
client timeout (currently 15 seconds) measured from planned arrival. A late
result cannot erase a timeout. The denominator for completed RPS remains the
arrival window. Any incomplete cohort fails the performance test.

Before checking the cohort, the candidate writes `ARRIVALS.json` beside its
report, including missed slots. Array order is schedule order. Durations are
nanoseconds from planned arrival except `PlannedOffset` (from window start).
`Failed` is the union of failures. `Missed`, `TimedOut`, `ReadError` and
`Truncated` can overlap. Truncation indicates a stream parser exit without
a terminal event. A read error after the terminal event still fails.
No request or response bodies are recorded.

- First byte is the first response body byte. TTFT is the first nonempty
  SSE content event. A valid stream requires content, a separate `[DONE]`
  event and clean EOF. JSON requires a complete successful text response
  (16 MiB limit). JSON has no TTFT or TPOT.
- Use nearest rank, sorted item `ceil(p*n)`, over successful observations.
  For two or more content frames, divide last minus first content time by
  frame count minus one for mean gap. For frame-estimated TPOT divide the
  same interval by reported completion tokens minus one. Fewer than two
  frames or tokens makes TPOT inapplicable. Missing usage on multiple frames
  is pending. Never substitute requested tokens or engine timing.
- The mixed test process includes clients, mocks and any embedded gateway.
  Its RSS is the lifetime high-water mark (Darwin bytes, Linux KiB converted
  to bytes), and CPU is the interval user plus system delta. JSON uses
  `testProcessLifetimePeakRssMiB` and `testProcessCpuSeconds` in place of
  the ambiguous old keys. Negative self measurements are unavailable.
- Set `INFERBRAID_PERF_PIDS` to comma-separated external PIDs. The candidate
  includes the launched Core PID automatically. `External` contains timestamped
  RSS bytes and cumulative CPU seconds from Linux procfs or Darwin ps. Only
  difference counters for the same PID and start marker. Darwin ps is coarse
  and adds subprocess overhead. Do not attribute a shared process to one stage.
- Set `INFERBRAID_PERF_CGROUP` to a dedicated Linux cgroup v2 directory for
  memory.current, memory.peak and cpu.stat usage_usec converted to seconds.
  The peak includes history since creation or reset. Do not add group and
  member costs. Null fields and absent series mean unavailable. Zero is data.

### Reproduce the regression checks

From the repository root, with real upstream variables unset, use an isolated
report directory. The Linux example uses an arm64 Docker host and local Alpine
image. PID 1 and the container cgroup only exercise collection.

```sh
d=$(mktemp -d)
export INFERBRAID_PERF_REPORT_DIR="$d/reports"
go test -count=1 -v ./tests/perf -run 'TestP0|TestCandidate|TestBaseline'
make test-perf
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go test -c -o "$d/perf" ./tests/perf
docker run --rm --network none -v "$d/perf:/perf:ro" \
  -v "$PWD/tests/perf/testdata:/testdata:ro" \
  -e INFERBRAID_PERF_PIDS=1 -e INFERBRAID_PERF_CGROUP=/sys/fs/cgroup \
  alpine:latest sh -c '/perf -test.v && grep -m1 -A6 CgroupCurrent /out/PERF_REPORT.json'
```

At base `53e5371` on Darwin arm64, the partial HTTP body passed, RSS was
24,830,279,680 bytes for a 24,248,320-byte peak, and P95 of 1 and 2 ns
was 1 ns. The fixtures now require failure, unscaled Darwin bytes and 2 ns.
The two-slot cross-window fixture requires one completion and one cut,
giving 1 completed request/s. A single failure invalidates a smoke run.
For 200 independent zero-error trials the unadjusted one-sided 95% upper
bound is `1 - 0.05^(1/200)` (1.4867%), above 0.1%. With ten independent
reset blocks of twenty it is 25.8866% for zero bad blocks. Twenty failures
in one such block count as one bad block. Without established independence
the bound remains pending.

## Paired measurement

See [P1 v1](p1/README.md) for the external replay driver, offline verdict,
Linux smoke run and dedicated measurement requirements.

## Static gateway smoke

Run these from the repository root with Go 1.26.12, Bash, OpenSSL and local Linux
Docker. The second command accepts individual names such as `apisix`. It builds
a Linux test binary and mounts only the probe, report template and synthetic
configuration read-only. No host port is published. Image pulls require registry
access. Each gateway and both mocks share a network-disabled container with
loopback ports 19080–19082, one CPU, 1536 MiB and 256 PIDs. These are limits
for a functional test. CPU time, memory consumption and capacity are unknown.

```sh
tests/perf/compare.sh --self-test
go test -count=1 -v ./tests/perf -run '^Test(ComparisonAnswer|GatewayComparisonCore)$'
tests/perf/compare.sh
```

On 2026-12-26 the following paths passed JSON and SSE for A, then JSON and
SSE for B. The Core test used the source in this checkout on Darwin/arm64.
The [runner](compare.sh) pins OCI index digests for the external gateways.
To verify a tag, run `docker buildx imagetools inspect IMAGE:TAG` and compare
the index digest before changing any pin. Sizes below are local Linux/arm64
`docker image inspect` Size values in bytes, excluding the mounted probe.
Shared layers, download sizes and production dependencies can differ.

| Release and source license | Tested path and operational requirements | Image tag and size |
| --- | --- | --- |
| InferBraid [Apache-2.0](../../LICENSE) | Merged process, temporary SQLite, two one-endpoint pools, Admin publish and admission twice, weights 100/0 then 0/100 without restart | Local Go test, no image |
| [LiteLLM v1.115.1](https://github.com/BerriAI/litellm/releases/tag/v1.115.1) [MIT with separate enterprise terms](https://github.com/BerriAI/litellm/blob/v1.115.1/LICENSE) | Proxy model alias, local cost map, ephemeral master key, no database or commercial key | `ghcr.io/berriai/litellm:v1.115.1` 1754040314 |
| [Envoy AI Gateway v1.3.0](https://github.com/envoyproxy/ai-gateway/releases/tag/v1.3.0) [Apache-2.0](https://github.com/envoyproxy/ai-gateway/blob/v1.3.0/LICENSE) | Standalone aigw run and Envoy, AIGatewayRoute and AIServiceBackend, no cluster or EPP | `envoyproxy/ai-gateway-cli:v1.3.0` 417288363 |
| [Apache APISIX 3.21.0](https://github.com/apache/apisix/releases/tag/3.21.0) [Apache-2.0](https://github.com/apache/apisix/blob/3.21.0/LICENSE) | Standalone YAML data plane, one worker, ai-proxy-multi endpoint override, no etcd | `apache/apisix:3.21.0-debian` 494581184 |

All paths reuse the synthetic `mock-gpt` request, mock servers and Chat reader.
Every phase must exit successfully and log exactly one run and explicit pass
for TestGatewayComparisonContainer. The shell self-test rejects missing,
renamed, skipped and failed results even with a package-level PASS.
Each call must reach exactly the selected mock once. JSON must return the
full mock reply including the upstream model and prompt. SSE must concatenate
to exactly `perf` across the fixture's single-line data events. Both require
one choice ending with `finish_reason=stop`. SSE also requires [DONE] and EOF
without an error event. TestComparisonAnswer exercises truncation, abnormal
finish reasons, missing terminators and content after stop. The fixture emits
a stop chunk before usage because LiteLLM rejected the original stream without
a finish reason even though it terminated. A wrong-key Core request must return
401 with zero hits. To check the routing assertion, temporarily change the A
port to 19082 in the runner. APISIX returned successful JSON but the probe
failed with [0 1] instead of [1 0].

External phases start fresh containers with both mocks listening and only the
selected endpoint configured. Expect cumulative hits [2 0] then [0 2] across
the two runs, versus [2 0] then [2 2] in the continuous Core process. This
checks cold configuration replacement. Concurrent candidate scoring, live
external reconfiguration, in-flight continuity, retries under failure, auth
parity and production or performance comparisons remain unverified. Use the
verbose per-call output for evidence. The suite's generic report is empty for
this smoke.
