# Linux calibration preflight

Run from the repository root with Python 3.12+ and a local Docker Unix
context. Use a fresh private directory for each attempt. Keep failed logs.

```sh
python3 -B -m unittest discover -s tests/perf/lab -v
d=$(mktemp -d)
python3 -B tests/perf/lab/lab.py smoke > "$d/wiring.jsonl"
```

Only use a trusted local python:3.12-slim image. The tool resolves and records
its immutable ID before launch. It starts three disposable containers on a
fresh internal network with no published ports, writable host mounts or
persistent stores. One GET travels load → DUT stub → mock on private TCP
38471. Each role has a private cgroup namespace, one distinct logical CPU
(0/1/2), 0.1 CPU quota and 64 MiB. Allow for slow interpreter startup.
Exit zero checks wiring, monotonic elapsed time and cgroup readback only.
Server elapsed time includes waiting for the client. Before/after snapshots
exclude interpreter startup from CPU deltas but peaks include it.
Timing starts after the initial snapshot and ends before the final one.
Zero CPU use invalidates the probe. Any throttle delta disqualifies the
interval for calibration, even on exit zero. Cleanup selects full IDs by
both exact name and a fresh owner label, including a second sweep on
timeout. A daemon outage or still later create can require manual cleanup.
After a hard interruption inspect the printed run name and owner label
before manually removing only those IDs. Never prune the host.

## Dedicated lab

Three dedicated Linux hosts are recommended. Run the corresponding
command on each host, saving stdout separately. Repeat before each arm.

```sh
python3 -B tests/perf/lab/lab.py dut
python3 -B tests/perf/lab/lab.py load
python3 -B tests/perf/lab/lab.py model
```

Exit 2 flags insufficient visible cores, memory or controllers. Missing files
or unsupported hosts are errors. Require 8 physical cores and 16 GiB visible
on DUT, 4 and 8 GiB on each peer, with at least 8 GiB available on each.
Allow extra RAM for OS overhead. These are conservative host screens.
Other designs may use isolated Linux partitions or VMs with documented
exclusive physical cores (including siblings), reserved non-overcommitted
RAM, bounded network and storage contention, per-role cgroups and verified
generator and model headroom under load. Guest inventories alone cannot
establish isolation. Keep the same combined DUT quota in every design. Zero only clears this screen. All records
retain accepted=false. Verify physical placement, native ISA, no shared
siblings, IRQ placement, governor, co-tenancy, network and clock overhead
independently. Archive kernel, image and binary hashes, configuration, seed,
trace and lock with an externally signed manifest. Measure intervals on one
monotonic clock per process. Check clock offset and drift before aligning
one-second series. Compare timing enabled vs disabled on the same replay.

On reserved infrastructure place gateway and **all** helpers including UDS
plugins under one fresh cgroup v2 parent with four exclusive cores,
cpu.max 400000 100000 and memory.max 8589934592. Verify effective sets,
ancestor limits and membership. Use new ports, store and report directory
per arm. Collect parent and per-process CPU, RSS, FD, memory.peak, events,
PSI, throttle deltas, queue and inflight series throughout. Reject contention,
throttling or peer saturation. The smoke tool neither provisions these hosts
nor starts a gateway. Use the paired replay driver and freeze/replay tools
from PR 26 separately. Its stats.slope estimates the latter-half queue trend
and stats.boundary checks supplied levels. Live ladder control, simultaneous
slope bounds, reset evidence and A/A scheduling still require lab orchestration.

## Run budget per homogeneous cell

1. Run an independent same-host A/A pilot (at least 1218 measured seconds).
   Follow P1 autocorrelation and deadline rules to freeze block length B.
   Before each arm warm for at least max(60 s, twice longest stream) and
   require three consecutive 30 s mean inflights within 5% of their combined
   mean. Budget overlapping windows only when measured during warmup.
   Never sample unstable arms. Drain fully between arms.
2. Freeze ten randomized pairs. At cell rate r use at least
   B × ceil(max(180, 6B, 2000/r)/B) seconds per arm per round. Require
   10,000 planned and 10,000 valid per applicable quantile per arm across
   rounds, plus 30 blocks. With B=30 s and r=10/s, 210 s yields 21,000
   planned per arm and 20 × (90+210) = 100 minutes per A/A cell.
   For a 120 s stream with illustrative 150 s deadline, B=150 s and r=10/s,
   20 × (240+900) = 380 minutes. At r=0.5/s that becomes 1430 minutes.
   Add pilot, drain, resets, setup and separate comparisons. Do not pool
   token bands, stream types, paths, observer modes or load levels.
3. Continuous blocks do not prove independence. For m=22 bounds and a
   0.001 zero-error budget, ceil(log(0.05/22)/log(0.999)) = 6084 independent
   units per arm. With equal-size IID reset blocks, round up to 609 per
   round at B=30 s, or 101.5 hours per pair series before reset and warmup
   costs. Pre-register extra blocks. Without evidence leave pending.
4. After signing the common capacity reference and safe cap, search each
   arm in fixed 10% increments through at most 300% with equal windows.
   Require latter-half one-second queue slope upper bound ≤0.01 requests/s,
   drain, population SLO and error bounds. Confirm last stable and first
   failed levels independently with ten new pairs each. No ranking on
   missing, nonmonotone or uncertain boundaries. Compare 60/90% separately.
   Keep this synthetic work separate from GPU and production gates.
