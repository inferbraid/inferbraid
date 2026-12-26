"""A4 replay inputs only. Deployment and signature checks are external."""
import hashlib
import json
import math
import re
import sys

import verdict as v
from stats import require

PATHS = {"weighted": "G", "builtin": "B", "static": "E"}


def jobs(s):
    names = "model modelVersion engineVersion gatewayVersion pluginVersion l1 gpu"
    hashes = "modelDigest imageDigest pluginDigest driverDigest"
    numbers = "refreshMS sampleMS ttlMS seconds input tokens concurrency deadline"
    fields = names+" "+hashes+" "+numbers+" candidates queueUnit capacityRPS scorer"
    require(set(s) == set(fields.split()), "unexpected or missing field")
    a, b = s["candidates"]
    for c in (a, b):
        require(set(c) == {"id", "generation"}, "candidate fields")
    require(a["id"] != b["id"], "duplicate candidate")
    for value in [s[k] for k in names.split()] + list(a.values()) + list(b.values()):
        require(re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._/+:-]*", value), "identifier")
    for k in hashes.split():
        require(re.fullmatch(r"sha256:[0-9a-f]{64}", s[k]), "digest")
    for k in numbers.split():
        require(type(s[k]) is int and s[k] > 0, "positive integer")
    cap = s["capacityRPS"]
    require(type(cap) in (int, float) and math.isfinite(cap) and cap > 0
            and s["seconds"] <= 9223372036 and s["deadline"] <= 3600
            and cap*s["seconds"] < 2**53, "replay range")
    require(s["queueUnit"] == "requests" and s["sampleMS"] < s["ttlMS"]
            and s["scorer"] == "external-static-unmodified", "engine or scorer")

    # Bind every P1 Job to the same inventory, including the external binary.
    cells, plans = {}, {}
    lock = dict(a4=s, registration=dict(candidate=s["gatewayVersion"], cells=cells),
                plans=plans)
    for scenario in ("balanced", "backlog-first"):
        for load in (60, 90):
            rate = cap*load/100
            if rate.is_integer():
                rate = int(rate)
            for mode in ("json", "sse"):
                for arm, path in PATHS.items():
                    key = f"{scenario}-{load}-{mode}-{arm}"
                    cells[key] = dict(against="candidate", path=path, observer="off",
                                      fault="none", mode=mode, rate=rate,
                                      **{k: s[k] for k in ("model", "input", "tokens",
                                                           "deadline", "concurrency")})
                    plans[key] = dict(seconds=s["seconds"])
    return {k: v.job(lock, k, 0, "B") for k in cells}


def check(matrix, prefix, traces):
    for arm, trace in zip(PATHS, traces, strict=True):
        expected = matrix[prefix+"-"+arm]
        require(v.digest(trace["Job"]) == v.digest(expected), "job mismatch")
        rows = trace["Arrivals"]
        require(isinstance(rows, list) and len(rows) == math.ceil(
            expected["Rate"] * expected["Seconds"]), "arrival count")
        require(all(r["Stream"] is (expected["Mode"] == "sse") for r in rows),
                "stream mismatch")


if __name__ == "__main__":
    try:
        spec, *args = sys.argv[1:]
        inventory = v.load(spec)
        matrix = jobs(inventory)
        if not args:
            print(next(iter(matrix.values()))["Lock"])
        else:
            pin, key, *paths = args
            require(pin == next(iter(matrix.values()))["Lock"], "wrong lock")
            if key in matrix:
                driver, plugin = paths
                for path, field in ((driver, "driverDigest"), (plugin, "pluginDigest")):
                    with open(path, "rb") as f:
                        actual = hashlib.file_digest(f, "sha256").hexdigest()
                    require("sha256:"+actual == inventory[field], "binary mismatch")
                print(json.dumps(matrix[key]))
            else:
                check(matrix, key, map(v.load, paths))
                print("matched replay metadata only")
    except (LookupError, ValueError, TypeError, OSError, OverflowError, AttributeError):
        sys.exit("invalid A4 inventory, pin, job or traces")
