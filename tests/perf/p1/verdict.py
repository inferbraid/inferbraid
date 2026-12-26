"""Offline P1 v1 replay. Never grants release or merge approval."""
from bisect import bisect_right
import hashlib
import json
import math
import sys
from pathlib import Path
from random import Random
from fractions import Fraction

from stats import bootstrap, compare, exact, rare, require, schedule

NS_PER_MS = 1_000_000
MODES = ("off", "builtin", "external", "both")
PATHS = ("D", "P", "G", "B", "E", "M")
RESOURCES = ("cpu", "rss", "bytes", "allocs")
EXTRA = {("B", "G"): .5, ("E", "B"): 1., ("E", "G"): 1.5, ("M", "E"): .5}


def load(path):
    return json.loads(Path(path).read_text(), parse_constant=lambda v: require(False, v))


def load_evidence(path):
    # Preserve malformed numeric observations for per-cell rejection.
    return json.loads(Path(path).read_text(), parse_constant=lambda _: None)


def stable(means, seconds, longest):
    require(seconds >= max(90, 2*longest) and len(means) == 3, "short warmup")
    means = list(map(exact, means))
    total = sum(means)
    require(total > 0 and all(20*abs(3*v-total) <= total for v in means), "unstable warmup")


def metrics(c):
    result = ["total"]
    if c["mode"] == "sse":
        result += ["byte", "ttft"]
        if c["multi"]:
            result += ["gap", "frame"]
            if c["engine"]:
                result.append("engine")
    return result


def bypass(c):
    return c["against"] == "candidate" and c["fault"] != "none"


def limits(c):
    slo = c["slo"]
    keys = metrics(c)
    bounds = {"rps": (slo["minimum"], True), "ratio": (.95, True)}
    for k in keys:
        if k not in ("gap", "byte"):
            bounds[k+"99"] = (0, False)
        if k in ("ttft", "frame", "engine") or (k == "total" and c["mode"] == "json"):
            bounds[k+"95"] = (slo[k+"95"], False)
    contrast = c["path"] != c["reference"] or c["observer"] != c["refObserver"]
    if contrast or bypass(c):
        bounds = {k: v for k, v in bounds.items() if k.endswith("95") or k == "rps"}
        require(c["load"] == 60 or c["fault"] != "none", "unsigned path contrast")
    if not contrast and not bypass(c):
        for k in RESOURCES:
            bounds[k] = (1.10, False)
    path, ref = c["path"], c["reference"]
    if bypass(c):
        bounds["extra"] = (2., False)
        bounds["bypassRatio"] = (1.1, False)
    elif c["load"] == 60 and path != ref:
        bounds["extra"] = (EXTRA[path, ref], False)
    elif c["load"] == 60 and c["observer"] != c["refObserver"]:
        bounds["extra"] = (.5, False)
    return bounds


def prepare(c, m):
    require(c["mode"] in ("sse", "json") and c["path"] in PATHS
            and c["reference"] in PATHS and c["observer"] in MODES
            and c["refObserver"] in MODES, "unsupported cell")
    contrast = c["path"] != c["reference"] or c["observer"] != c["refObserver"]
    require(isinstance(c["fault"], str) and c["fault"].strip(), "invalid fault")
    if bypass(c):
        require(not contrast and c.get("refFault") == "none", "healthy reference required")
    else:
        require(c.get("refFault", c["fault"]) == c["fault"]
                and contrast == (c["against"] == "candidate"), "invalid comparator")
    if c["observer"] != c["refObserver"]:
        require(c["refObserver"] == "off" and c["path"] == c["reference"], "mixed contrast")
    require(c["path"] in "GBEM" and c["reference"] in "GBEM", "reference-only path")
    require(c["mode"] != "json" or not c["multi"], "JSON TPOT")
    require(type(c["multi"]) is bool and type(c["engine"]) is bool
            and type(c["long"]) is bool and type(c["probes"]) is int, "cell types")
    if c["long"]:
        require(c["mode"] == "sse" and c["longest"] >= 120, "long stream")
    if c["mode"] == "sse" and c["multi"]:
        require(c["tokens"] >= 2, "multi-token cell")
    require(c["deadline"] >= c["longest"], "short deadline")
    require(c["model"] and c["deadline"] <= 3600 and c["probes"] >= 0, "invalid job")
    require(c["topology"] and c["candidates"] > 0 and c["input"] > 0 and c["tokens"] > 0
            and c["load"] > 0 and c["longest"] >= 0 and c["design"]
            and c["seed"] >= 0 and c["concurrency"] > 0, "incomplete registration")
    for key in (["total", "ttft", "gap"] if c["mode"] == "sse" else ["total"]):
        require(c["slo"][key] > 0, "unsigned request SLO")
    require(all(v > 0 for k, (v, _) in limits(c).items() if not k.endswith("99")),
            "unsigned population SLO")
    b, w = schedule(c["pilot"], c["deadline"], c["rate"], .05/m, c["units"], .001)
    if "minBlocks" in c:
        require(type(c["minBlocks"]) is int and c["minBlocks"] >= 6, "invalid extension")
        w = max(w, b*c["minBlocks"])
    rng = Random(c["seed"])
    return dict(block=b, seconds=w, slots=math.ceil(w*c["rate"]),
                order=[rng.choice(["AB", "BA"]) for _ in range(10)])


def block():
    return dict(n=0, errors=0, timeout=0, cut=0, good=0, tokens=0, missing=0,
                data={})


def arrival(x, c, b):
    b["n"] += 1
    require(x["Stream"] is (c["mode"] == "sse"), "wrong stream cell")
    require(all(type(x[k]) is bool for k in
                ("Failed", "Missed", "ReadError", "Truncated", "TimedOut")), "outcome flags")
    clocks = ["Total", "DispatchDelay"]
    if x["Stream"]:
        clocks.extend(("FirstByte", "FirstContent", "LastContent", "Terminal"))
    require(all(type(x[k]) is int and x[k] >= 0 for k in clocks), "invalid nanoseconds")
    timeout = x["TimedOut"] or x["Total"] >= exact(c["deadline"])*10**9
    b["timeout"] += timeout
    b["cut"] += x["Truncated"]
    if timeout or x["Missed"] or x["Failed"] or x["ReadError"] or x["Truncated"]:
        b["errors"] += 1
        return
    require(0 < x["Total"] and 0 <= x["DispatchDelay"] <= x["Total"], "invalid clock")
    values = {"total": x["Total"]}
    tokens = x["OutputTokens"]
    if tokens is None:
        b["missing"] += 1
    else:
        require(type(tokens) is int and tokens >= 0, "invalid tokens")
        b["tokens"] += tokens
    if x["Stream"]:
        first, last, frames = x["FirstContent"], x["LastContent"], x["ContentFrames"]
        require(x["DispatchDelay"] <= x["FirstByte"] <= first <= last <= x["Terminal"]
                <= x["Total"] and first > 0 and frames >= 1, "invalid stream")
        values.update(byte=x["FirstByte"], ttft=first)
        if frames >= 2:
            values["gap"] = Fraction(last-first, frames-1)
            require(tokens is not None, "missing usage")
            if tokens >= 2:
                values["frame"] = Fraction(last-first, tokens-1)
                if c["engine"]:
                    require(x["EngineMs"] > 0, "missing engine timing")
                    values["engine"] = exact(x["EngineMs"])*NS_PER_MS
        require(("frame" in values) == c["multi"], "TPOT applicability mismatch")
    b["good"] += all(v <= exact(c["slo"][k])*NS_PER_MS for k, v in values.items()
                     if k in ("total", "ttft", "gap"))
    for k, v in values.items():
        b["data"].setdefault(k, []).append(v)


def arm(c, plan, trace):
    stable(trace["warm"], trace["warmSeconds"], c["longest"])
    require(trace["drained"] is True and trace["isolated"] is True, "drain or isolation")
    n = plan["seconds"]//plan["block"]
    blocks = [block() for _ in range(n)]
    require(len(trace["Arrivals"]) == plan["slots"] and len(trace["resources"]) == n,
            "incomplete trace")
    for i, x in enumerate(trace["Arrivals"]):
        offset = int(i/c["rate"]*1e9)
        require(x["PlannedOffset"] == offset, "schedule mismatch")
        arrival(x, c, blocks[offset//(plan["block"]*10**9)])
    for b, resource in zip(blocks, trace["resources"]):
        for values in b["data"].values():
            values.sort()
        for k in RESOURCES:
            require(nonnegative(resource[k]), "invalid resource "+k)
            b[k] = exact(resource[k])
    return blocks


def pooled_rank(series, p):
    """Find an exact order statistic without materializing repeated blocks."""
    series = [v for v in series if v]
    target = (sum(map(len, series))*p + 99)//100
    require(target, "empty bootstrap sample")
    low, high = min(v[0] for v in series), max(v[-1] for v in series)
    while low < high:
        pivot = (low+high)/2
        if pivot == high:
            pivot = low
        indices = [bisect_right(v, pivot) for v in series]
        if sum(indices) >= target:
            high = max(v[i-1] for v, i in zip(series, indices) if i)
        else:
            low = min(v[i] for v, i in zip(series, indices) if i < len(v))
    return low


def summarize(blocks, seconds, detail=False, needed=None):
    n = sum(b["n"] for b in blocks)
    errors = sum(b["errors"] for b in blocks)
    ok = n-errors
    require(ok, "no valid observations")
    result = dict(rps=Fraction(sum(b["good"] for b in blocks), seconds),
                  rss=max(b["rss"] for b in blocks))
    for k in ("cpu", "bytes", "allocs"):
        total = sum(b[k] for b in blocks)
        require(math.isfinite(total), "resource sum overflow: "+k)
        result[k] = Fraction(total, ok)
    result["cpu"] *= 1000
    if detail:
        require(all(math.isfinite(x) for x in result.values()), "resource summary overflow")
        result.update(completed=ok/seconds, error=errors/n,
                      timeout=sum(b["timeout"] for b in blocks)/n,
                      cut=sum(b["cut"] for b in blocks)/n,
                      tokens=None if any(b["missing"] for b in blocks)
                      else sum(b["tokens"] for b in blocks)/seconds)
    for k in set().union(*(b["data"] for b in blocks)):
        values = [b["data"].get(k, []) for b in blocks]
        for p in ((50, 95, 99) if detail else (95, 99)):
            if detail or k+str(p) in needed:
                result[k+str(p)] = Fraction(pooled_rank(values, p), NS_PER_MS)
    return result


def statistic(c, draw, seconds):
    a, b = (summarize(side, seconds, needed=set(limits(c)) | {"ttft99", "total99"}) for side in zip(*draw))
    out = dict(rps=b["rps"])
    if "ratio" in limits(c):
        out["ratio"] = b["rps"]/a["rps"]
    tail = "ttft99" if c["mode"] == "sse" else "total99"
    for k in limits(c):
        if k.endswith("99"):
            delta = b[k]-a[k]
            if c["against"] == "aa":
                delta = abs(delta)
            out[k] = delta-max(Fraction(1, 5), a[k]/20)
        elif k.endswith("95"):
            out[k] = b[k]
        elif k in RESOURCES:
            out[k] = Fraction(b[k], a[k])
        elif k == "extra":
            out[k] = b[tail]-a[tail]
        elif k == "bypassRatio":
            out[k] = b[tail]/a[tail]
    return out


def error_bounds(blocks, units, alpha):
    if units == "iid":
        return rare(sum(b["errors"] for b in blocks), sum(b["n"] for b in blocks), alpha)
    require(units == "reset" and len({b["n"] for b in blocks}) == 1, "invalid reset")
    return 0., rare(sum(b["errors"] > 0 for b in blocks), len(blocks), alpha)[1]


def combine(states):
    return "fail" if "fail" in states else "pass" if states and all(
        s == "pass" for s in states) else "pending"


def evaluate(c, plan, runs, m, aa):
    require(len(runs) == 10, "ten pairs required")
    pairs, report = [], []
    for i, run in enumerate(runs):
        require(run["order"] == plan["order"][i], "pair order")
        require(run["matched"] is True, "unmatched candidates or hits")
        sides = [arm(c, plan, run[k]) for k in "AB"]
        pairs.append(list(zip(*sides)))
        report.append([summarize(side, plan["seconds"], True) for side in sides])
    flat = list(zip(*(pair for r in pairs for pair in r)))
    for side in flat:
        require(len(side) >= 30 and sum(b["n"] for b in side) >= 10000, "small cell")
        for k in metrics(c):
            require(sum(len(b["data"].get(k, [])) for b in side) >= 10000, "small "+k)
    a, b = [error_bounds(side, c["units"], .05/m) for side in flat]
    ci = bootstrap(pairs, m, c["seed"], lambda d: statistic(c, d, 10*plan["seconds"]))
    ci["errorDelta"] = b[0]-a[1], b[1]-a[0]
    bounds = limits(c) | {"errorDelta": (.001, False)}
    states = {k: compare(ci[k], *v) for k, v in bounds.items()}
    if aa:
        if a[1]-b[0] > .001:
            states["errorDelta"] = "pending"
        for k in ("cpu", "rss", "bytes", "allocs", "ratio"):
            floor = Fraction(19, 20) if k == "ratio" else Fraction(10, 11)
            if ci[k][0] < floor or ci[k][1] > 1/floor:
                states[k] = "pending"
    state = combine(list(states.values()))
    if aa and state != "pass":
        state = "pending"
    deltas = [{k: y[k]-x[k] for k in x.keys() & y.keys()
               if x[k] is not None and y[k] is not None} for x, y in report]
    return report_numbers(dict(state=state, intervals=ci, checks=states, rounds=report,
                               deltas=deltas, errorArms=[a, b]))


def report_numbers(value):
    """Convert exact statistics to JSON numbers only after all decisions."""
    if isinstance(value, Fraction):
        return float(value)
    if isinstance(value, dict):
        return {k: report_numbers(v) for k, v in value.items()}
    if isinstance(value, (tuple, list)):
        return type(value)(map(report_numbers, value))
    return value


def digest(obj):
    return hashlib.sha256(json.dumps(obj, sort_keys=True, allow_nan=False,
                                     separators=(",", ":")).encode()).hexdigest()


def freeze(reg):
    require(reg["protocol"] == "p1-v1" and reg["cells"], "protocol")
    for k in ("driver", "anchor", "parent", "candidate", "environment", "signer"):
        require(reg[k], "missing "+k)
    active = [c for c in reg["cells"].values() if c["status"] == "measure"]
    # Both tails are used for decisions. Reserve four binomial bounds per comparison.
    m = sum(2*len(limits(c))+4 for c in active)
    plans = {}
    for key, c in reg["cells"].items():
        if c["status"] != "measure":
            require(c["status"] in ("pending", "incomparable", "na") and c["reason"],
                    "unexplained exclusion")
            continue
        require(c["against"] in ("parent", "anchor", "candidate", "aa")
                and (c["fault"] == "none" or c["probes"] > 0), "comparison")
        plans[key] = prepare(c, m)
    for c in active:
        if c["against"] != "aa":
            pilot = reg["cells"][c["calibration"]]
            require(pilot["status"] == "measure" and pilot["against"] == "aa"
                    and all(pilot[k] == c[k] for k in ("topology", "path", "candidates",
                            "observer", "rate", "load", "fault", "mode", "input",
                            "tokens", "long", "longest", "multi", "engine", "model", "slo",
                            "units", "deadline", "concurrency")), "unmatched calibration")
    return dict(registration=reg, plans=plans, m=m)


def job(lock, key, index, arm):
    reg = lock["registration"]
    c, plan = reg["cells"][key], lock["plans"][key]
    require(0 <= index < 10 and arm in ("A", "B"), "unknown job")
    version = "parent" if c["against"] == "aa" else (
        c["against"] if arm == "A" else "candidate")
    return dict(Lock=digest(lock), Cell=key, Pair=index, Arm=arm,
                Fault="none" if arm == "A" and bypass(c) else c["fault"],
                Version=reg[version], Path=c["reference" if arm == "A" else "path"],
                Observer=c["refObserver" if arm == "A" else "observer"],
                Rate=c["rate"], Deadline=c["deadline"], Seconds=plan["seconds"],
                Input=c["input"], Tokens=c["tokens"], Concurrency=c["concurrency"],
                Model=c["model"], Mode=c["mode"])


def nonnegative(value):
    return type(value) in (int, float) and value >= 0 and (
        type(value) is int or math.isfinite(value))


def safety(c, evidence):
    """Collect independent checks even when another field is absent."""
    failures, missing = [], []
    violations = evidence.get("violations")
    if not isinstance(violations, list):
        missing.append("missing violations")
    else:
        failures.extend("violation: "+str(v) for v in violations)
    probes = evidence.get("probes")
    if not isinstance(probes, list):
        missing.append("missing probes")
    else:
        if len(probes) != c["probes"] or any(type(x) is not bool for x in probes):
            missing.append("invalid probe count or outcome")
        failures.extend(f"probe {i}" for i, x in enumerate(probes) if x is False)
    cycles = evidence.get("cycles")
    if not isinstance(cycles, list) or len(cycles) != 3:
        missing.append("missing drain cycles")
    for i, cycle in enumerate(cycles if isinstance(cycles, list) else []):
        if not isinstance(cycle, dict):
            missing.append(f"invalid cycle {i}")
            continue
        for name in ("fd", "goroutines", "rss"):
            pair = cycle.get(name)
            label = f"cycle {i} {name}"
            if not isinstance(pair, list) or len(pair) != 2 or not all(map(nonnegative, pair)):
                missing.append("invalid "+label)
                continue
            start, end = pair
            if (end*10 > start*11 if name == "rss"
                    else end > start+5 and end*20 > start*21):
                failures.append(label)
        if cycle.get("growing") is True:
            failures.append(f"cycle {i} sustained RSS growth")
        elif cycle.get("growing") is not False:
            missing.append(f"invalid cycle {i} growth")
    if c["fault"] != "none":
        recovery = evidence.get("recoverySeconds")
        if not nonnegative(recovery):
            missing.append("invalid recoverySeconds")
        elif recovery > 30:
            failures.append("slow recovery")
    return failures, missing


def cell_result(lock, key, evidence):
    c = lock["registration"]["cells"][key]
    if c["status"] != "measure":
        return dict(state=c["status"], reason=c["reason"])
    if not isinstance(evidence, dict):
        evidence = {}
    failures, missing = safety(c, evidence)
    pairs = evidence.get("pairs")
    if not isinstance(pairs, list) or len(pairs) != 10:
        missing.append("ten pairs required")
    else:
        for i, pair in enumerate(pairs):
            for side in "AB":
                trace = pair.get(side) if isinstance(pair, dict) else None
                expected = job(lock, key, i, side)
                if not isinstance(trace, dict) or trace.get("Job") != expected:
                    missing.append(f"wrong job {i}{side}")
                elif ((c["fault"] != "none" or "observedFault" in trace)
                      and trace.get("observedFault") != expected["Fault"]):
                    missing.append(f"unverified injection {i}{side}")
    if not failures and not missing:
        try:
            json.dumps(evidence, allow_nan=False)
        except ValueError:
            missing.append("non-finite observation")
    if failures or missing:
        return dict(state="fail" if failures else "pending", failures=failures,
                    missing=missing, reason="; ".join(failures+missing))
    return evaluate(c, lock["plans"][key], pairs, lock["m"], c["against"] == "aa")


def replay(lock, raw, expected):
    require(digest(lock) == expected and raw["lock"] == expected, "registration changed")
    reg = lock["registration"]
    require(freeze(reg) == lock, "schedule changed")
    cells = {}
    inputs = raw.get("cells")
    if not isinstance(inputs, dict):
        inputs = {}
    for key, c in reg["cells"].items():
        try:
            result = cell_result(lock, key, inputs.get(key))
            # A malformed summary must not poison strict export of the family.
            json.dumps(result, allow_nan=False)
            cells[key] = result
        except (ValueError, KeyError, TypeError, IndexError, ArithmeticError, AttributeError) as err:
            cells[key] = dict(state="pending", reason=str(err))
    states = [v["state"] for v in cells.values() if v["state"] != "na"]
    if any(c["status"] == "measure" and c["against"] != "aa" for c in reg["cells"].values()):
        for key, c in reg["cells"].items():
            if c["status"] == "measure" and c["against"] != "aa":
                aa = reg["cells"].get(c.get("calibration"))
                if not aa or aa.get("against") != "aa" or cells[c["calibration"]]["state"] != "pass":
                    result = cells[key]
                    if result["state"] != "fail":
                        result["state"] = "pending"
                    result.setdefault("missing", []).append("A/A unresolved")
                    result["reason"] = "; ".join(filter(None, (result.get("reason"), "A/A unresolved")))
                    states.append("pending")
    # Same-fault AA or version comparisons never establish the bypass budget.
    missing_bypass = []
    for key, c in reg["cells"].items():
        if c["status"] == "measure" and c["fault"] != "none" and not bypass(c):
            calibration = key if c["against"] == "aa" else c["calibration"]
            if not any(x["status"] == "measure" and bypass(x)
                       and x["calibration"] == calibration for x in reg["cells"].values()):
                missing_bypass.append(key)
    if missing_bypass:
        states.append("pending")
    return dict(state=combine(states), cells=cells, lock=expected,
                missingBypass=missing_bypass, mergeApproved=False)


if __name__ == "__main__":
    match sys.argv[1:]:
        case ["freeze", registration, output]:
            lock = freeze(load(registration))
            with open(output, "x") as f:
                json.dump(lock, f, sort_keys=True, indent=2, allow_nan=False)
            print(digest(lock))
        case ["job", path, key, index, arm, url, output]:
            print(json.dumps(job(load(path), key, int(index), arm) | dict(URL=url, Output=output)))
        case ["replay", path, source, expected]:
            result = replay(load(path), load_evidence(source), expected)
            print(json.dumps(result, sort_keys=True, allow_nan=False))
            sys.exit({"pass": 0, "fail": 1, "pending": 2}[result["state"]])
        case _:
            sys.exit("freeze REG LOCK | replay LOCK EVIDENCE EXPECTED_SHA256")
