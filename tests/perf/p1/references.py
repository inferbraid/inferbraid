"""Descriptive same-round deltas only. Input maps path to a P0 arrival artifact."""
import json
import sys

from verdict import arm, load, report_numbers, summarize

CONTRASTS = ("G-P", "B-G", "E-B", "M-G", "P-D", "G-D", "B-D", "E-D", "M-D")


def differences(table):
    out = {}
    for name in CONTRASTS:
        target, reference = name.split("-")
        if target not in table or reference not in table:
            out[name] = {"state": "pending"}
            continue
        a, b = table[target], table[reference]
        out[name] = {k: a[k]-b[k] for k in a.keys() & b.keys()
                     if a[k] is not None and b[k] is not None}
    return out


if __name__ == "__main__":
    _, path, key, traces = sys.argv
    lock = load(path)
    c, plan = lock["registration"]["cells"][key], lock["plans"][key]
    table = {k: summarize(arm(c, plan, t), plan["seconds"], True)
             for k, t in load(traces).items()}
    print(json.dumps(report_numbers(dict(round=table, differences=differences(table))), sort_keys=True))
