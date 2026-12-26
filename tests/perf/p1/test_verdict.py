from fractions import Fraction
import unittest
from pathlib import Path
from random import Random

import references
import stats
import verdict as v


def fixture():
    return v.load(Path(__file__).with_name("example.json"))


def sample(i):
    return dict(PlannedOffset=int(i/12*1e9), DispatchDelay=0, Stream=False,
                Total=1000000, OutputTokens=32, Missed=False, TimedOut=False,
                Failed=False, ReadError=False, Truncated=False)


def synthetic(lock):
    plan = lock["plans"]["pilot"]
    arm = dict(warm=[1, 1, 1], warmSeconds=90, isolated=True, drained=True,
               resources=[dict(cpu=2, rss=10, bytes=5, allocs=1)]*6,
               Arrivals=[sample(i) for i in range(plan["slots"])])
    cycle = dict(fd=[10, 10], goroutines=[10, 10], rss=[10, 10], growing=False)
    return dict(lock=v.digest(lock), cells={"pilot": dict(violations=[], probes=[],
                cycles=[cycle]*3, pairs=[dict(order=o, matched=True,
                    A=arm | {"Job": v.job(lock, "pilot", i, "A")},
                    B=arm | {"Job": v.job(lock, "pilot", i, "B")})
                    for i, o in enumerate(plan["order"])])})


class Verdict(unittest.TestCase):
    def test_exact_tails(self):
        self.assertEqual(stats.rank([0]*100+[1]*43900, .05/22), 0)
        for m in range(1, 10001):
            n = max(10000, 2000*m)
            a = Fraction(1, 20*m)
            self.assertEqual(stats.rank_index(n, a), (n-1)//(20*m))
            self.assertEqual(stats.rank_index(n, 1-a), n-1-n//(20*m))
        c = fixture()["cells"]["pilot"]
        c.update(mode="sse")
        c["slo"]["ttft95"] = 1000
        self.assertEqual(2*len(v.limits(c))+4, 22)

    def test_recovery(self):
        reg = fixture()
        c = reg["cells"]["pilot"]
        reg["cells"] = {"pilot": c}
        c.update(fault="uds", probes=1)
        lock = v.freeze(reg)
        raw = synthetic(lock)
        e = raw["cells"]["pilot"]
        e["probes"] = [True]
        for pair in e["pairs"]:
            for side in "AB":
                pair[side]["observedFault"] = "uds"
        for bad in (-1, None, False, True, "0", float("nan"), float("inf"), -float("inf")):
            e["recoverySeconds"] = bad
            result = v.replay(lock, raw, raw["lock"])
            self.assertIn("invalid recoverySeconds", result["cells"]["pilot"]["missing"])
            self.assertEqual(result["state"], "pending")
        for value in (0, 30, 30.01):
            e["recoverySeconds"] = value
            failures, missing = v.safety(c, e)
            self.assertEqual(bool(failures), value > 30)
            self.assertFalse(missing)
        self.assertNotIn("bypassRatio", v.limits(c))

    def test_bypass(self):
        reg = fixture()
        c = reg["cells"]["pilot"]
        c.update(fault="uds", probes=1)
        b = reg["cells"]["bypass"] = c | dict(against="candidate", calibration="pilot")
        for ref in ("uds", "another", None):
            b["refFault"] = ref
            with self.assertRaises(ValueError):
                v.freeze(reg)
        b["refFault"] = "none"
        lock = v.freeze(reg)
        self.assertEqual(v.limits(b)["extra"], (2., False))
        self.assertEqual(v.limits(b)["bypassRatio"], (1.1, False))
        e = synthetic(lock)["cells"]["pilot"]
        e.update(probes=[True], recoverySeconds=5)
        for i, pair in enumerate(e["pairs"]):
            for side in "AB":
                j = v.job(lock, "bypass", i, side)
                self.assertEqual(j["Fault"], "none" if side == "A" else "uds")
                self.assertEqual(j["Version"], reg["candidate"])
                pair[side].update(Job=j, observedFault="uds")
        result = v.cell_result(lock, "bypass", e)
        self.assertEqual(result["state"], "pending")
        self.assertIn("unverified injection 0A", result["missing"])
        for pair in e["pairs"]:
            pair["A"]["observedFault"] = "none"
        self.assertEqual(v.cell_result(lock, "bypass", e)["state"], "pass")

    def test_failure_precedence(self):
        reg = fixture()
        reg["cells"]["other"] = dict(reg["cells"]["pilot"])
        lock = v.freeze(reg)
        raw = synthetic(lock)
        raw["cells"]["other"] = None
        e = raw["cells"]["pilot"]
        del e["probes"]
        e["cycles"] = [dict(fd=[1, 99], rss=[10, 12]), None]
        result = v.replay(lock, raw, raw["lock"])
        self.assertEqual(result["state"], "fail")
        self.assertEqual(result["cells"]["other"]["state"], "pending")
        pilot = result["cells"]["pilot"]
        self.assertIn("missing probes", pilot["missing"])
        self.assertIn("invalid cycle 1", pilot["missing"])
        self.assertEqual(pilot["failures"], ["cycle 0 fd", "cycle 0 rss"])

    def test_binomial(self):
        self.assertAlmostEqual(stats.upper(0, 200, .05), .014867, places=6)
        self.assertAlmostEqual(stats.upper(1, 10, .05), .3941633, places=6)
        self.assertEqual(stats.rare(10, 10, .05)[1], 1)
        self.assertEqual(stats.rare(0, 10, .05)[0], 0)
        blocks = [dict(n=20, errors=0) for _ in range(10)]
        blocks[0]["errors"] = 20
        self.assertEqual(v.error_bounds(blocks, "reset", .05), (0, stats.upper(1, 10, .05)))
        with self.assertRaises(ValueError):
            v.error_bounds(blocks, "unknown", .05)

    def test_schedule(self):
        reg = fixture()
        c = reg["cells"]["pilot"]
        self.assertEqual(v.freeze(reg)["plans"]["pilot"]["seconds"], 180)
        c["minBlocks"] = 12
        self.assertEqual(v.freeze(reg)["plans"]["pilot"]["seconds"], 360)
        c["units"] = "reset"
        lock = v.freeze(reg)
        self.assertLessEqual(stats.upper(0, lock["plans"]["pilot"]["seconds"]//30*10,
                                         .05/lock["m"]), .001)
        with self.assertRaises(ValueError):
            stats.decay([0, 1]*1000)
        with self.assertRaises(ValueError):
            v.stable([1, 1, 2], 240, 120)
        with self.assertRaises(ValueError):
            v.stable([1]*3, 239, 120)
        del c["slo"]["minimum"]
        with self.assertRaises(KeyError):
            v.freeze(reg)

    def test_pooled_rank(self):
        rng = Random(12)
        series = [sorted(rng.random() for _ in range(17)) for _ in range(5)]
        for p in (50, 95, 99):
            self.assertEqual(v.pooled_rank(series*2, p), stats.rank(sum(series*2, []), p/100))

    def test_pairs_and_ladder(self):
        rounds = [[(i+j, i+j+1) for j in range(6)] for i in range(10)]
        ci = stats.bootstrap(rounds, 1, 1, lambda d: {"delta": sum(b-a for a, b in d)})
        self.assertEqual(ci["delta"], (60, 60))
        self.assertEqual(stats.compare((.94, .96), .95, True), "pending")
        self.assertEqual(stats.compare((.9, .94), .95, True), "fail")
        self.assertEqual(stats.slope(list(range(10))), 1)
        rows = [(10, "pass"), (20, "fail")]
        self.assertEqual(stats.boundary(rows, rows), (10, 20))
        with self.assertRaises(ValueError):
            stats.boundary(rows+[(30, "pass")], rows)

    def test_arrival(self):
        c = fixture()["cells"]["pilot"]
        b = v.block()
        v.arrival(sample(0), c, b)
        self.assertEqual(b["data"], {"total": [1.]})
        for flag in ("TimedOut", "Missed", "ReadError", "Truncated", "Failed"):
            v.arrival(sample(1) | {flag: True}, c, b)
        v.arrival(sample(1) | {"Total": 5000000000}, c, b)
        self.assertEqual(b["errors"], 6)
        with self.assertRaises(ValueError):
            v.arrival(sample(1) | {"Failed": None}, c, v.block())
        c.update(mode="sse")
        c["slo"].update(ttft=1500, gap=100)
        x = sample(1) | dict(Stream=True, FirstByte=100, FirstContent=200,
                             LastContent=200, Terminal=300, ContentFrames=1)
        v.arrival(x, c, b)
        self.assertNotIn("frame", b["data"])
        c.update(multi=True)
        x.update(ContentFrames=2, LastContent=999999, Terminal=1000000)
        v.arrival(x, c, b)
        self.assertAlmostEqual(b["data"]["frame"][0], .999799/31)
        self.assertEqual(b["data"]["gap"], [.999799])

    def test_evidence(self):
        lock = v.freeze(fixture())
        raw = synthetic(lock)
        key = raw["lock"]
        cell = raw["cells"]["pilot"]
        cell["pairs"].pop()
        self.assertEqual(v.replay(lock, raw, key)["state"], "pending")
        cell["violations"].append("duplicate")
        self.assertEqual(v.replay(lock, raw, key)["state"], "fail")
        with self.assertRaises(ValueError):
            v.replay(lock, raw, "changed")

    def test_contrasts(self):
        c = fixture()["cells"]["pilot"]
        for (path, ref), limit in v.EXTRA.items():
            other = c | dict(path=path, reference=ref, against="candidate")
            self.assertEqual(v.limits(other)["extra"], (limit, False))
        for observer in v.MODES[1:]:
            self.assertEqual(v.limits(c | dict(observer=observer))["extra"], (.5, False))
        result = references.differences({"G": {"rps": 1}, "P": {"rps": 3}})
        self.assertEqual(result["G-P"]["rps"], -2)
        self.assertEqual(result["G-D"]["state"], "pending")

    def test_bad_evidence(self):
        lock = v.freeze(fixture())
        raw = synthetic(lock)
        cell = raw["cells"]["pilot"]
        def check(expected):
            self.assertEqual(v.replay(lock, raw, raw["lock"])["cells"]["pilot"]["state"], expected)
        cell["pairs"][0]["A"]["Job"]["Version"] = "candidate"
        check("pending")
        cell["cycles"][0]["fd"] = [10, 16]
        check("fail")
        cell["cycles"] = []
        cell["probes"] = [False]
        check("fail")

    def test_noise_and_regression(self):
        reg = fixture()
        c = reg["cells"]["pilot"]
        reg["cells"]["parent"] = c | dict(against="parent", calibration="pilot")
        lock = v.freeze(reg)
        raw = synthetic(lock)
        pairs = raw["cells"]["pilot"]["pairs"]
        bad = [x | {"Total": 5000000} for x in pairs[0]["B"]["Arrivals"]]
        for pair in pairs:
            pair["B"]["Arrivals"] = bad
        plan = lock["plans"]["pilot"]
        # Same paired observations, different interpretation of the experiment.
        for aa, key, state in [(True, "pilot", "pending"), (False, "parent", "fail")]:
            result = v.evaluate(reg["cells"][key], plan, pairs, lock["m"], aa)
            self.assertEqual(result["state"], state)
            self.assertEqual(result["checks"]["total99"], "fail")

    def test_end_to_end(self):
        lock = v.freeze(fixture())
        raw = synthetic(lock)
        result = v.replay(lock, raw, raw["lock"])
        self.assertEqual(result["cells"]["pilot"]["state"], "pass", result)
        self.assertEqual(result["state"], "pending")
        self.assertFalse(result["mergeApproved"])


if __name__ == "__main__":
    unittest.main()
