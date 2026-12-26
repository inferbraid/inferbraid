# P1 v1 paired measurement

Experimental, synthetic only. No signed Linux anchor exists. A2.5 and hot-path
approval remain pending. A verdict covers only the registered family.
`mergeApproved` is always false. Preserve previous registrations and failed
runs. Run commands at repository root unless indicated.

## Independent replay

Use Go 1.26.12 and CPython 3.12 (standard library only). Pin the binary and
interpreter image by digest for each campaign. The example deliberately
contains pending, incomparable and inapplicable cells. Its A/A arm has
constant synthetic observations. It is unsuitable for selecting thresholds.

```sh
d=$(mktemp -d)
export GOCACHE="$d/go" GOPROXY=off INFERBRAID_PERF_REPORT_DIR="$d/reports"
go test -count=1 ./tests/perf -run 'TestP0|TestBaseline|TestCandidate'
# Requires a local python:3.12-slim image and two available VM CPUs.
P1_CPUS=8-9 sh tests/perf/p1/linux-smoke.sh
cd tests/perf/p1
python3 -B -m unittest -v
id=$(python3 -B verdict.py freeze example.json "$d/lock")
python3 -B - "$d" <<'PY'
import json, sys
from test_verdict import synthetic
from verdict import load
d = sys.argv[1]
with open(d+"/raw", "x") as f:
    json.dump(synthetic(load(d+"/lock")), f)
PY
for i in 1 2; do
  python3 -B verdict.py replay "$d/lock" "$d/raw" "$id" >"$d/result$i" || test "$?" = 2
done
cmp "$d/result1" "$d/result2"
```

Exit 0 means every applicable registered bound passed. Exit 1 includes
confirmed failures or invalid input (inspect stderr). Exit 2 denotes pending.
An absent mandatory observation, unproven independence, unresolved correlation,
overlapping interval, noisy A/A, or insufficient count cannot pass. Explicit
`na` excludes only predeclared inapplicability. `incomparable` blocks a family
claim. Do not turn missing observations into zeros.

## Registration and collection

1. Use dedicated Linux cgroup v2 hosts. Reserve at least 8 physical cores and
   16 GiB on the DUT host, exclusive 4 CPU / 8 GiB combined gateway and
   auxiliaries. Use separate generator and mock hosts (start with 4 cores /
   8 GiB each and verify headroom). For real engines add two identical GPU
   replicas, fixed L1, balanced and single-endpoint queue cases. Record CPU
   model, governor, sibling placement, IRQ affinity, host load, PSI, throttle
   deltas, free memory and co-tenants before and during each arm. Reject
   contention, throttling or missing isolation evidence. Docker CPU pinning
   on a shared VM does not reserve physical CPUs. Use fresh cgroups, stores,
   ports and private report directories. Mount no shared writable build cache.
2. Archive immutable main anchor, parent and candidate SHAs, binaries,
   configuration and driver hashes, exact provider versions, licenses,
   enabled capabilities, topology, network/TLS, connection reuse, timeout,
   authentication, logging, cache, weights, quantization, batching and GPU.
   Disable retries, fallback and continuation. Register any pre-send retry
   separately. Sign the environment manifest and registration digest outside
   this tool before candidate sampling. A digest detects changed inputs only
   when independently retained. The labels supplied by the lab do not prove
   deployment identity or isolation.
3. Run a separate same-host A/A pilot. Populate `pilot` with aligned one-second
   queue depth, inflight, latency and error series and drain evidence. Collect
   at least 1218 seconds to cover all searched lags. Search first lag through
   600 with ten consecutive absolute autocorrelations below 0.1; constant
   series add no constraint. Block seconds are the ceiling of the maximum
   of twice the largest lag, 30 and deadline. Round the maximum of 180 s,
   six blocks and 2000/rate up to whole blocks. Increase the fixed window
   before running to cover zero-error power at family alpha. Reset designs
   require independent, identically distributed equal-size resets between
   blocks with separate evidence. An ordinary continuous run cannot justify
   that assumption. Provide the design evidence identifier under `design`.
4. Copy example.json. Expand one cell per topology, path, candidate count,
   observer, offered load, fault, JSON/SSE, token band, long flag and comparator.
   Register all exclusions with reason. Record stream mix and seed in the
   environment manifest. Recommended mix 128/32, 1024/128, 4096/512 at
   60/30/10%, streams 0/80/100%, 5% 120 s long streams. Use disjoint
   homogeneous traces for each verdict. Input repetitions and output caps
   are workload hints. Verify the replay corpus and actual lengths separately.
   Use one DP and two replicas for functional claims. Mark 8/32 as synthetic,
   up to 512 for microbenchmarks. Freeze capacity fractions 60/90%, plus
   30/110%, double bursts, one hour pressure and ten minutes drain for
   scheduling, lifecycle and release changes. No cross-cell pooling.
5. Set short JSON total 4000 and total95 3000 ms. For SSE set total 4000,
   ttft 1500, gap 100, ttft95 1000 and, when applicable, frame95 and engine95
   60 ms. Sign other bands, minimum good RPS, deadlines and long limits per
   cell. Register `against: aa` (parent on both arms), `parent`, `anchor` and
   `candidate` (cross-path within candidate). Each non-AA cell names its
   matched AA key in `calibration`. Run AA first, evaluate it before starting
   candidates and re-register with larger integer `minBlocks` after excessive noise.
   Keep AA evidence in the final bundle. Missing parent paths need separate
   signed absolute latency, throughput and resource budgets before establishing
   their first anchor. Leave these pending in v1.
6. Freeze once to a fresh lock as above. Archive the printed canonical SHA-256,
   order and deterministic arrival rule floor(i/rate × 1e9) ns. Follow the
   ten AB/BA orders exactly. Inspect collection only after five pairs.
   Stop immediately on safety failures. No early pass or optional extension.
   Warm for at least max(60 s, twice longest stream), including three 30 s
   inflight means each within 5% of their mean. Drain between arms.
   At 30 s blocks, 12 RPS and 90 s warmup, reserve at least 90 minutes
   per comparison (20 × 270 s) plus pilot, drain and setup. Reset designs
   can take days. Use the generated seconds and order to budget each cell.

Build one driver and use it unchanged against independently deployed versions.
The lab owns Admin publication, authentication fixtures, path selection,
warmup and server instrumentation. The driver uses the test Host and fake
Bearer credential from P0. Use only dedicated mock targets.

```sh
# From repository root on the generator
go test -c -o "$d/perf" ./tests/perf
cd tests/perf
export P1_REPLAY=$(python3 -B p1/verdict.py job "$d/lock" pilot 0 A \
  http://127.0.0.1:18080 "$d/arm.json")
INFERBRAID_PERF_REPORT_DIR="$d/report-A" "$d/perf" -test.run '^TestP1Replay$'
```

The driver emits Job, Arrivals and External. The local sampler includes the
driver. Attribute server resources only to independent server measurements.
Preserve original traces and join sidecars into the following evidence shape
(see test_verdict.synthetic for a complete executable example).

- Root `lock` is the signed digest. `cells[key]` contains `violations` (list),
  `probes` (one boolean per registered attempt), `recoverySeconds` for faults,
  three `cycles` and ten `pairs`. Each cycle supplies before/after pairs for
  fd, goroutines and rss plus growing. Fail FD/goroutine growth above max(5,
  5%), RSS growth above 10% or sustained growth, recovery over 30 s.
  Record any unauthorized access, secret leak, illegal pick, upstream after
  rejection, duplicate inference, wrong or cut old stream, revived revocation,
  leaked lease or healthy host drop as a violation even in a partial bundle.
- Pair fields are order, matched (candidate order, scores, ties and hit
  verified per request), A and B. Each arm extends the driver output with
  warm (three means), warmSeconds, isolated, drained and resources. Each block
  supplies combined CPU seconds, peak rss bytes, allocated bytes and allocs
  as cpu/rss/bytes/allocs. Archive separate process curves, cgroup peaks,
  FD, goroutines, connections, queues, leases, stage timings and allocations.
  Never sum cgroup and member counters. Do not compare Go allocations
  across languages. Supply engine TPOT separately as EngineMs per arrival.
- G has only required built-ins. B adds built-in Score. E swaps B's algorithm
  to Linux UDS. M adds a verified extra healthy filter and retains built-in
  Pick. Collapse duplicate mandatory filters. Hold authentication, admission,
  protocol and Pick constant. Cross each with off, builtin, external and both
  observers if supported. Only G/off is minimal. Lock event fields, sampling
  and sink rate. Separate serialization, queue, RPC, compute and write costs,
  plus instrumentation on/off. D direct and P demo are references. Use
  `python3 -B references.py LOCK CELL ROUND.json` for descriptive same-round
  differences on a path-to-arm map. Use equivalent response replay when G
  cannot match hits. Keep selection benefit separate. G−P mixes multiple changes.

## Decision rules

Only successful complete arrivals enter nearest-rank P50/P95/P99. Each arm
needs 10,000 planned arrivals, 10,000 valid values per applicable quantile
and 30 blocks. A late outcome never clears a timeout. JSON uses completion.
SSE separates first byte, first content, completion, mean gap, frame estimate
and engine timing. Register single-frame or single-token cases separately.
Good RPS counts requests satisfying all applicable per-request limits over
the arrival window. Population P95 is checked separately.

Use CPython Random (MT19937), seeded per cell, choice of ten pairs with
replacement and choices of whole paired blocks within each drawn pair.
Recompute pooled statistics for max(10000, 2000m) draws. Reserve both tails
per statistic and four binomial bounds per comparison; alpha = 0.05/m.
Compare nearest-rank alpha and 1−alpha limits. Report P99 excess in ms after
subtracting max(5% reference, 0.2 ms). Require CPU/allocations/RSS ratios
≤1.10 and good RPS ratio ≥0.95. At 60% use TTFT P99 (JSON completion)
B−G 0.5, E−B 1, E−G 1.5, M−E 0.5, observer−off 0.5 ms. Fault bypass must
meet both 2 ms and 10%. Use exact binomial inversion for independent
requests. Error delta interval is [candidate L − reference U, candidate U
− reference L]. For independent reset blocks count any failure as bad and
use zero request lower bound. Require upper delta ≤0.001. At unadjusted
95%, 200 zero errors still allow 1.4867%. Never bootstrap zero errors to pass.

Capacity and external claims require separate lab evidence. Search fixed
10% steps up to the signed cap ≤300%. Require the upper bound of second-half
one-second queue slope ≤0.01 requests/s, drain, population SLO and errors.
stats.slope and stats.boundary support point estimation and ladder checks.
Independently repeat both boundary levels for ten pairs. Never reuse search
samples. Uncertain, nonmonotone or unbounded results preclude ranking.
No automated competitor ranking, real GPU, orchestration, independent
developer study or production acceptance is provided by this tool.

## Initial feasibility record (2026-12-26)

Parent e16242a, Go 1.26.0 linux/arm64 driver, Docker Desktop on arm64,
emulated amd64 Python mock image ID
`sha256:723f5e668f1236dad0dddf33cafd94cf6761ae91d42885cc04213133fb41d6d9`.
The linux-smoke.sh run used CPUs 8–9, quota 2, 2 GiB, no external network.
Another container consumed 177% CPU before the run; Linux PSI CPU some
avg10 ranged from 19.55 to 35.39 during pre-arm checks. Concurrent builds
were active. Each direct arm had 200 completed requests at 10/s over 20 s.
Completion P99 in ms was JSON 151.261 / 68.503 and SSE 87.329 / 12.216.
These are rejected calibration samples. No gateway comparison, warmup,
independence proof, signed budgets or qualifying A/A windows were obtained.
The offline synthetic replay returned pending, with identical output on two
CPython 3.15.2 runs. Reproduce independently using the commands above.

## Fault comparisons and replay validation

Rebuild the driver and regenerate traces after the review update. Every
job now records `Fault`. For any fault experiment, join `observedFault`
on each arm from the independent injector log, including `"none"` for
the healthy control. Keep the source log for review. The driver labels
the planned condition and does not inject faults or attest to them.

- Register fault A/A on the parent with the same fault in both arms.
  Version comparisons also keep the fault fixed. Neither supplies a bypass
  bound. A family without the corresponding bypass experiment stays pending
  and reports the uncovered keys in `missingBypass`.
- Copy that A/A cell for the bypass comparison, set `against` to `candidate`,
  `calibration` to the fault A/A key and `refFault` to `none`. Use the same
  candidate version, path and observer. A is healthy and B has the registered
  fault. Require both 2 ms and 10% bounds. Reject mismatched jobs and absent
  or inconsistent injection observations.
- Record a finite nonnegative numeric `recoverySeconds` and at least one
  preregistered probe for a fault. Values above 30 seconds fail. Invalid
  durations are pending. Review `failures` and `missing` together. A recorded
  hard failure takes precedence over absent or malformed evidence elsewhere.
  Null cells cannot cancel evaluation of other cells.

Bootstrap nearest ranks use exact fractions 1/(20m) and (20m−1)/(20m).
For m=22 and 44,000 replicates, the one-based ranks are 100 and 43,900.

## Exact decision boundaries

Keep driver times in integer nanoseconds through selection of the pooled
order statistic. Frame and token intervals retain rational denominators.
Compare exact differences, rates and ratios to decimal budgets before
converting report values to JSON numbers. No epsilon is applied. For
example, 30,000,002 ns to 32,000,002 ns meets both the inclusive 2 ms
and 10% bypass limits. One more nanosecond breaches the absolute limit.
At 20,000,000 ns both limits bind. Per-request SLOs include equality,
while arrival at the deadline counts as a timeout.

Every supplied observedFault must agree with the job, even on healthy
cells. Fault comparisons still require independent observations on both
arms. Resource counters must be finite nonnegative numbers. Booleans,
overflowing aggregates and non-serializable summaries leave the affected
cell pending. A hard failure in another cell remains visible.

[A4 three-arm replay inputs](A4.md) | [简体中文](A4.zh-CN.md)
