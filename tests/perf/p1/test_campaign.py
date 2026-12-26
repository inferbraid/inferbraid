import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

import campaign as cp
import stats
from test_verdict import fixture, sample
import verdict as v


def spec():
    reg = fixture()
    c = reg["cells"]["pilot"]
    del c["pilot"]
    reg["cells"] = {"aa": c}
    return dict(registration=reg, bounds=200, errorLimit=.001, capacity=20, cap=60)


def rows():
    return [dict(drained=True, **{k: [1]*1218 for k in cp.SERIES}) for _ in "AB"]


class Campaign(unittest.TestCase):
    def test_freeze(self):
        lock = cp.register(spec(), rows())
        self.assertEqual(lock, cp.register(spec(), rows()))
        self.assertEqual({p["seconds"] for p in lock["plans"].values()}, {1020})
        self.assertNotEqual(lock["plans"]["search-10"]["order"],
                            lock["plans"]["confirm-10"]["order"])
        for change in (dict(bounds=10), dict(cap=310), dict(cap=20), dict(capacity=30)):
            with self.assertRaises(ValueError):
                cp.register(spec() | change, rows())
        bad = rows()
        bad[1]["queue"].pop()
        with self.assertRaises(ValueError):
            cp.register(spec(), bad)

    def test_slope(self):
        for data in ([1]*180, list(range(210)), [100]*90+[0]*90, list(range(180))[::-1]):
            self.assertAlmostEqual(cp.trend(cp.trend_blocks(data, 30)), stats.slope(data))
        with self.assertRaises(ValueError):
            cp.trend(cp.trend_blocks([0]*29, 30))

    def test_ladder(self):
        seen = []

        def evaluate(key):
            seen.append(key)
            return "pass" if key.endswith("-10") else "fail"

        self.assertEqual(cp.ladder([10, 20, 30], evaluate), (10, 20))
        self.assertEqual(seen, ["search-10", "search-20", "confirm-10", "confirm-20"])
        for states in (["pass", "pass"], ["fail"], ["pass", "pending"],
                       ["pass", "fail", "pass", "pass"]):
            with self.assertRaises(ValueError):
                cp.ladder([10, 20], lambda k: states.pop(0))

    def test_drain_and_reuse(self):
        archive = cp.Archive(None, None)
        job = dict(Cell="search-10", Pair=0, Arm="A", Seconds=1, Rate=1, Deadline=4)
        trace = dict(Job=job, isolated=True, headroom=True, throttled=False,
                     system="linux", cgroup=2, cpuLimit=4, memoryLimit=8 << 30, exclusive=True,
                     capture="first", Arrivals=[sample(0)], rawHash=v.digest([sample(0)]))
        ready = dict(inflight=[1]*90, isolated=True)
        end = dict(drained=True, outstanding=0)
        with patch.object(archive, "event", side_effect=[ready, trace, end]):
            archive.arm(job, 4)
        other = job | dict(Cell="confirm-10")
        with patch.object(archive, "event", side_effect=[
                ready, trace | dict(Job=other, capture="new"), end]):
            with self.assertRaisesRegex(ValueError, "reused"):
                archive.arm(other, 4)
        for change in (dict(headroom=False), dict(throttled=True), dict(memoryLimit=100),
                       dict(cpuLimit=1), dict(exclusive=False), dict(rawHash="changed")):
            with patch.object(archive, "event", side_effect=[ready, trace | change, end]):
                with self.assertRaisesRegex(ValueError, "isolation|reservation|changed"):
                    archive.arm(job, 4)
        with patch.object(archive, "event", side_effect=[ready, trace, dict(drained=False)]):
            with self.assertRaises(cp.Unsafe):
                archive.arm(job, 4)
        for samples in ([1]*89, [1]*60+[2]*30, [1]*90):
            with patch.object(archive, "event", side_effect=[
                    ready | dict(inflight=samples), end]) as event:
                with self.assertRaises(ValueError):
                    archive.arm(job, 120 if len(set(samples)) == 1 else 4)
                self.assertEqual(event.call_args.args[0], "search-10-0-A-drain")

    def test_replay(self):
        with TemporaryDirectory() as d:
            archive = cp.Archive(Path(d), None)
            for suffix, payload in (("json", dict(event="e", value=1)),
                                    ("reply", dict(event="e", violations=[]))):
                Path(d, "e."+suffix).write_text(json.dumps(payload))
            archive.event("e", value=1)
            with self.assertRaises(ValueError):
                archive.event("e", value=2)
            Path(d, "e.reply").write_text('{"event":"e","violations":["duplicate"]}')
            with self.assertRaises(cp.Unsafe):
                archive.event("e", value=1)

    def test_full_schedule(self):
        # Exercise orchestration and the actual P1 statistic on a single
        # deterministic draw. This fixture never estimates uncertainty.
        cfg = spec()
        cfg.update(capacity=120, cap=20)
        cfg["registration"]["cells"]["aa"]["load"] = 10
        lock = cp.register(cfg, rows())
        cycle = dict(fd=[1, 1], goroutines=[1, 1], rss=[1, 1], growing=False)
        archive = cp.Archive(None, None)
        seen = []

        def respond(name, **request):
            if name.endswith("collection"):
                return dict(complete=True)
            if name.endswith("audit"):
                return dict(violations=[], probes=[], matched=[True]*10, cycles=[cycle]*3)
            if name.endswith("warm"):
                return dict(inflight=[1]*90, isolated=True)
            if name.endswith("drain"):
                return dict(drained=True, outstanding=0)
            job = request["job"]
            seen.append(name)
            n = job["Seconds"]
            rate = job["Rate"]
            arrivals = [dict(sample(i), PlannedOffset=int(i/rate*1e9),
                             Total=1000000+len(seen)) for i in range(n*int(rate))]
            return dict(Job=job, Arrivals=arrivals, isolated=True, headroom=True,
                        throttled=False, system="linux", cgroup=2, cpuLimit=4, memoryLimit=8 << 30, exclusive=True,
                        capture=name, rawHash=v.digest(arrivals),
                        resources=[dict(cpu=1, rss=1, bytes=1, allocs=1)]*(n//30),
                        queue=list(range(n)) if rate == 24 else [0]*n)

        def once(pairs, m, seed, statistic):
            result = statistic([b for pair in pairs for b in pair])
            return {k: (x, x) for k, x in result.items()}

        with patch.object(archive, "event", side_effect=respond), patch.object(
                stats, "bootstrap", once), patch.object(v, "bootstrap", once):
            report = {}
            self.assertEqual(cp.execute(lock, archive, report), (10, 20))
            json.dumps(report, allow_nan=False)
            self.assertEqual(len(set(seen)), 100)
            self.assertEqual(report["confirm-20"]["intervals"]["Bslope"], (1, 1))
            self.assertEqual(report["search-10"]["state"], "pass")

    def test_bootstrap_slope_interval(self):
        moments = list(cp.trend_blocks([i for i in range(180)], 30))
        ci = stats.bootstrap([moments]*10, 1, 42, lambda d: {"slope": cp.trend(d)})
        self.assertEqual(ci["slope"], (1, 1))
        self.assertEqual(stats.compare(ci["slope"], .01), "fail")
        self.assertEqual(stats.compare((0, .02), .01), "pending")

    def test_pilot_archive(self):
        cfg = spec()
        with TemporaryDirectory() as d:
            root = Path(d)
            active = cp.Archive(root, "synthetic")

            def reply(command, input, **kwargs):
                event = json.loads(input)
                job = event["job"]
                data = dict(event=event["event"], violations=[], isolated=True)
                if data["event"].endswith("warm"):
                    data.update(inflight=[1]*90)
                elif data["event"].endswith("drain"):
                    data.update(drained=True, outstanding=0)
                else:
                    arrivals = [sample(i) for i in range(1218*12)]
                    if job["Arm"] == "B":
                        arrivals[0]["Total"] += 1
                    data.update(rows()[0], Job=job, Arrivals=arrivals,
                                capture=job["Arm"], rawHash=v.digest(arrivals),
                                system="linux", cgroup=2, cpuLimit=4, memoryLimit=8 << 30, exclusive=True,
                                throttled=False, headroom=True)
                return json.dumps(data)

            with patch("campaign.subprocess.check_output", side_effect=reply):
                lock = cp.collect(cfg, active)
            self.assertEqual(lock, cp.collect(cfg, cp.Archive(root, None)))
            path = root/"pre-0-B-measure.reply"
            raw = v.load(path)
            raw["headroom"] = False
            path.write_text(json.dumps(raw))
            with self.assertRaisesRegex(ValueError, "isolation"):
                cp.collect(cfg, cp.Archive(root, None))
