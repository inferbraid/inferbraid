"""P1 laboratory scheduler. The external adapter owns deployment and metering."""
import argparse
import json
import math
import subprocess
from pathlib import Path
from fractions import Fraction

import stats
import verdict as v
from stats import require

SERIES = ("queue", "inflight", "latency", "errors")


def series(values, n):
    require(len(values) == n and all(map(v.nonnegative, values)), "invalid second series")
    return values


def counts(values, n, name):
    require(isinstance(values, list) and len(values) == n
            and all(type(x) is int and x >= 0 for x in values), "invalid "+name)


def warm(samples, longest):
    require(len(samples) >= 90, "short warmup")
    series(samples, len(samples))
    means = [sum(map(stats.exact, samples[i:i+30]), Fraction())/30
             for i in range(len(samples)-90, len(samples), 30)]
    v.stable(means, len(samples), longest)
    return v.report_numbers(means)


def pilot(rows):
    require(len(rows) == 2, "two pilot arms required")
    for row in rows:
        require(row["drained"] is True, "pilot drain")
        for key in SERIES:
            series(row[key], 1218)
    # Never concatenate arms across a reset. Keep the slower decay per metric.
    return dict(drained=True, **{k: max((row[k] for row in rows), key=stats.decay)
                                 for k in SERIES})


def register(spec, observations):
    reg = spec["registration"]
    c = reg["cells"]["aa"]
    require(list(reg["cells"]) == ["aa"] and c["against"] == "aa"
            and c["status"] == "measure" and c["fault"] == "none" and c["probes"] == 0,
            "one healthy A/A cell required")
    require(c["units"] == "iid" and c["design"].strip(), "requires independent requests")
    cap = spec["cap"]
    require(type(cap) is int and 20 <= cap <= 300 and cap % 10 == 0, "invalid cap")
    require(0 < spec["errorLimit"] <= .001 and spec["capacity"] > 0, "unsigned budget")
    require(stats.exact(c["rate"])*100 == stats.exact(spec["capacity"])*stats.exact(c["load"])
            and 0 < c["load"] <= cap,
            "A/A rate or safety cap")
    lowest = min(stats.exact(c["rate"]), stats.exact(spec["capacity"])/10)
    require(stats.exact(c["slo"]["minimum"]) <= lowest,
            "minimum good RPS exceeds offered load")
    c = dict(c, pilot=pilot(observations))
    levels = list(range(10, cap+1, 10))
    cells = {"aa": c}
    for phase in ("search", "confirm"):
        for level in levels:
            key = f"{phase}-{level}"
            cells[key] = dict(c, load=level, rate=float(stats.exact(spec["capacity"])*level/100),
                              seed=c["seed"]+len(cells))
    lock = v.freeze(dict(reg, cells=cells))
    # Reserve two tails on both arms for each population metric, error and slope.
    metrics = sum(k.endswith("95") or k == "rps" for k in v.limits(c))
    m = 2*len(v.limits(c))+4 + 4*(metrics+2)*(len(levels)+2)
    require(type(spec["bounds"]) is int and spec["bounds"] >= m, "short family budget")
    lock["m"] = spec["bounds"]
    plans = {k: v.prepare(cell, lock["m"]) for k, cell in cells.items()}
    seconds = max(p["seconds"] for p in plans.values())
    for k in plans:
        rate = cells[k]["rate"]
        _, powered = stats.schedule(c["pilot"], c["deadline"], rate, .05/lock["m"],
                                    "iid", spec["errorLimit"])
        seconds = max(seconds, powered)
    for k, plan in plans.items():
        plan.update(seconds=seconds, slots=math.ceil(seconds*cells[k]["rate"]))
    # Include both pilots. Each measured cell uses ten pairs, including
    # a fresh pair series at each of the two selected confirmation levels.
    warmup = max(90, math.ceil(2*c["longest"]))
    draws = max(10000, 2000*lock["m"])

    def budget(n):
        return dict(cells=n, arms=2+20*n, scheduledSeconds=2*(1218+warmup)+20*n*(seconds+warmup),
                    bootstrapDraws=n*draws)

    costs = dict(firstBoundary=budget(5), lastBoundary=budget(len(levels)+3))
    return dict(lock, plans=plans, costs=costs, specHash=v.digest(spec), pilotHash=v.digest(observations),
                levels=levels, errorLimit=spec["errorLimit"])


def trend_blocks(queue, size):
    """Keep the original relative second in each resampled block (OLS moments)."""
    require(len(queue) % size == 0, "partial block")
    require(all(type(x) is int and x >= 0 for x in queue), "invalid queue count")
    half = len(queue)//2
    for start in range(0, len(queue), size):
        xs = range(max(start, half), start+size)
        yield (len(xs), sum(xs), sum(queue[i] for i in xs),
               sum(i*i for i in xs), sum(i*queue[i] for i in xs))


def trend(moments):
    n, x, y, xx, xy = map(sum, zip(*moments))
    require(n*xx > x*x, "no queue time variation")
    return Fraction(n*xy-x*y, n*xx-x*x)


def capacity(lock, key, runs):
    c, plan, m = lock["registration"]["cells"][key], lock["plans"][key], lock["m"]
    pairs, points = [], []
    require(len(runs) == 10, "incomplete capacity")
    for i, run in enumerate(runs):
        require(run["matched"] is True and run["order"] == plan["order"][i], "pair mismatch")
        sides = []
        for side in "AB":
            trace = run[side]
            require(trace["Job"] == v.job(lock, key, i, side), "wrong job")
            blocks = v.arm(c, plan, trace)
            queue = series(trace["queue"], plan["seconds"])
            points.append(stats.slope(queue))
            for b, moment in zip(blocks, trend_blocks(queue, plan["block"]), strict=True):
                b["trend"] = moment
            sides.append(blocks)
        pairs.append(list(zip(*sides)))
    limits = {k: val for k, val in v.limits(c).items() if k.endswith("95") or k == "rps"}
    limits["slope"] = (.01, False)

    def statistic(draw):
        out = {}
        for label, side in zip("AB", zip(*draw)):
            summary = v.summarize(side, 10*plan["seconds"], needed=set(limits))
            summary["slope"] = trend(b["trend"] for b in side)
            out.update({label+k: summary[k] for k in limits})
        return out

    intervals = {}
    for label, side in zip("AB", zip(*(item for pair in pairs for item in pair))):
        require(len(side) >= 30 and sum(b["n"] for b in side) >= 10000, "small cell")
        for metric in v.metrics(c):
            require(sum(len(b["data"].get(metric, [])) for b in side) >= 10000, "small "+metric)
        intervals[label+"error"] = v.error_bounds(side, c["units"], .05/m)
    intervals.update(stats.bootstrap(pairs, m, c["seed"], statistic))
    limits["error"] = (lock["errorLimit"], False)
    checks = {name: stats.compare(ci, *limits[name[1:]]) for name, ci in intervals.items()}
    states = [v.combine([x for k, x in checks.items() if k.startswith(side)]) for side in "AB"]
    state = states[0] if states[0] == states[1] else "pending"
    return v.report_numbers(dict(state=state, intervals=intervals, checks=checks,
                                 roundSlopes=points))


def ladder(levels, evaluate):
    search, confirm = [], []
    for level in levels:
        state = evaluate(f"search-{level}")
        search.append((level, state))
        if state != "pass":
            break
    require(len(search) >= 2 and search[-1][1] == "fail", "unbounded or uncertain search")
    for level, _ in search[-2:]:
        confirm.append((level, evaluate(f"confirm-{level}")))
    return stats.boundary(search, confirm)


def check_boundary(archive, identity, stable, failed):
    """Independent records may veto a local boundary, never extend it."""
    audit = archive.event("boundary-audit", lock=identity, stable=stable, failed=failed)
    require(audit["lock"] == identity and audit["stable"] == stable
            and audit["failed"] == failed, "boundary audit mismatch")
    rows = audit["observations"]
    require(audit["complete"] is True and isinstance(rows, list), "incomplete boundary audit")
    for row in rows:
        level, state = row["level"], row["state"]
        require(type(level) is int and 10 <= level <= 300 and level % 10 == 0
                and isinstance(row["source"], str) and row["source"].strip(),
                "invalid independent observation")
        require((state == "pass" and level <= stable) or (state == "fail" and level >= failed),
                "contradictory or uncertain capacity evidence")


class Unsafe(Exception):
    pass


class Archive:
    """Append-only adapter exchange. Replay checks requests before consuming replies."""
    def __init__(self, root, adapter):
        self.root, self.adapter = root, adapter
        self.used = set()

    def event(self, name, **request):
        path = self.root / (name+".json")
        request = dict(event=name, **request)
        if self.adapter:
            with path.open("x") as out:
                json.dump(request, out, allow_nan=False)
            answer = json.loads(subprocess.check_output(
                [self.adapter], input=json.dumps(request), text=True,
                timeout=request.get("timeout", 60)))
            with path.with_suffix(".reply").open("x") as out:
                json.dump(answer, out, allow_nan=False)
        else:
            require(v.load(path) == request, "changed event")
            answer = v.load(path.with_suffix(".reply"))
        v.digest(answer)  # Reject non-finite numbers even on offline replay.
        if answer.get("violations"):
            raise Unsafe(str(answer["violations"]))
        require(answer["violations"] == [] and answer["event"] == name, "unverified event")
        return answer

    def arm(self, job, longest, block=None):
        name = f'{job["Cell"]}-{job["Pair"]}-{job["Arm"]}'
        minimum = max(90, math.ceil(2*longest))
        try:
            ready = self.event(name+"-warm", job=job, minimum=minimum, timeout=minimum+60)
            samples = ready["inflight"]
            means = warm(samples, longest)
            require(ready["isolated"] is True, "unisolated warmup")
            trace = self.event(name+"-measure", job=job, block=block,
                               timeout=math.ceil(job["Seconds"]+job["Deadline"]+60))
        finally:
            try:
                end = self.event(name+"-drain", job=job, timeout=600)
                require(end["drained"] is True and end["outstanding"] == 0, "not drained")
            except Exception as exc:
                raise Unsafe(f"drain could not be verified: {exc}") from exc
        require(trace.get("observedFault", "none") == "none", "unexpected fault")
        require(trace["Job"] == job and trace["isolated"] is True
                and trace["throttled"] is False and trace["headroom"] is True,
                "wrong job or insufficient isolation")
        require(trace["rawHash"] == v.digest(trace["Arrivals"]), "changed raw trace")
        require(len(trace["Arrivals"]) == math.ceil(job["Seconds"]*job["Rate"]),
                "incomplete arrivals")
        require(trace["system"] == "linux" and trace["cgroup"] == 2
                and trace["cpuLimit"] == 4 and trace["memoryLimit"] == 8 << 30
                and trace["exclusive"] is True, "insufficient DUT reservation")
        counts(trace.get("queue"), job["Seconds"], "queue")
        # The external sampler supplies a unique capture ID and raw hash.
        for field in ("capture", "rawHash"):
            token = trace[field]
            require(isinstance(token, str) and token.strip() and token not in self.used,
                    "missing or reused capture")
            self.used.add(token)
        if block:
            require(len(trace["resources"]) == job["Seconds"]//block, "resource blocks")
            for r in trace["resources"]:
                require(all(v.nonnegative(r[k]) and r[k] > 0 for k in v.RESOURCES),
                        "missing resource")
        return dict(trace, warm=means, warmSeconds=len(samples), drained=True)


def collect(spec, archive):
    reg = spec["registration"]
    c = reg["cells"]["aa"]
    # Use the P1 job envelope before a pilot-derived lock exists.
    template = dict(registration=reg, plans={"aa": dict(seconds=1218)})
    rows = []
    for side in "AB":
        job = dict(v.job(template, "aa", 0, side), Cell="pre", Lock=v.digest(spec))
        trace = archive.arm(job, c["longest"])
        errors = [0]*job["Seconds"]
        for i, x in enumerate(trace["Arrivals"]):
            require(x["PlannedOffset"] == int(i/c["rate"]*1e9), "pilot offset")
            b = v.block()
            v.arrival(x, c, b)
            errors[x["PlannedOffset"]//10**9] += b["errors"]
        counts(trace.get("errors"), job["Seconds"], "pilot errors")
        require(errors == trace["errors"], "pilot error buckets disagree with arrivals")
        require(not any(errors), "pilot request failed")
        rows.append({k: trace[k] for k in (*SERIES, "drained", "capture", "rawHash")})
    return register(spec, rows)


def execute(lock, archive, report):
    def evaluate(key):
        c, plan = lock["registration"]["cells"][key], lock["plans"][key]
        runs = []
        for i, order in enumerate(plan["order"]):
            pair = dict(order=order)
            for side in order:
                job = v.job(lock, key, i, side)
                pair[side] = archive.arm(job, c["longest"], plan["block"])
                v.arm(c, plan, pair[side])
            runs.append(pair)
            if i == 4:
                require(archive.event(key+"-collection", lock=v.digest(lock))["complete"] is True,
                        "collection incomplete")
        audit = archive.event(key+"-audit", lock=v.digest(lock))
        failures, missing = v.safety(c, audit)
        if failures:
            raise Unsafe(str(failures))
        require(not missing, str(missing))
        for pair, matched in zip(runs, audit["matched"], strict=True):
            pair["matched"] = matched
        result = (v.cell_result(lock, key, dict(audit, pairs=runs)) if key == "aa"
                  else capacity(lock, key, runs))
        report[key] = result
        return result["state"]

    require(evaluate("aa") == "pass", "A/A unresolved")
    stable, failed = ladder(lock["levels"], evaluate)
    check_boundary(archive, v.digest(lock), stable, failed)
    return stable, failed


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=("pilot", "run", "replay"))
    parser.add_argument("spec", type=Path)
    parser.add_argument("root", type=Path)
    parser.add_argument("expected", help="spec digest for pilot, lock digest otherwise")
    parser.add_argument("--adapter", type=Path)
    args = parser.parse_args()
    report = dict(state="pending", mergeApproved=False, cells={})
    try:
        spec = v.load(args.spec)
        live = args.mode != "replay"
        require(live == bool(args.adapter), "adapter required only for live collection")
        adapter = str(args.adapter.resolve()) if live else None
        initial = args.mode == "pilot"
        if initial:
            require(v.digest(spec) == args.expected, "spec changed")
            # Validate the whole registration before asking a lab to generate load.
            blank = dict(drained=True, **{k: [0]*1218 for k in SERIES})
            register(spec, [blank, blank])
            args.root.mkdir(mode=0o700)
        archive = Archive(args.root, adapter if initial else None)
        lock = collect(spec, archive)
        identity = v.digest(lock)
        report["lock"] = identity
        report["costs"] = lock["costs"]
        if initial:
            with (args.root/"lock").open("x") as out:
                json.dump(lock, out, allow_nan=False)
            print(json.dumps(report))
            return 2
        require(identity == args.expected == v.digest(v.load(args.root/"lock")), "lock changed")
        if live:
            # A run is never silently resumed, including after a lost response.
            with (args.root/"started").open("x") as out:
                out.write(identity)
        archive.adapter = adapter
        report["stablePercent"], report["failedPercent"] = execute(lock, archive, report["cells"])
        report["state"] = "confirmed"
    except Unsafe as exc:
        report.update(state="fail", reason=str(exc))
    except (ValueError, KeyError, TypeError, OSError, ArithmeticError, IndexError, AttributeError,
            subprocess.SubprocessError) as exc:
        report["reason"] = str(exc)
    print(json.dumps(report, allow_nan=False))
    return {"pending": 2, "fail": 1, "confirmed": 0}[report["state"]]


if __name__ == "__main__":
    raise SystemExit(main())
