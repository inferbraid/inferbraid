#!/usr/bin/env bash
set -euo pipefail

config="${1:?gate config is required}"
report="${2:-tests/perf/out/REAL_MODEL_REPORT.json}"

python3 - "$config" "$report" <<'PY'
import json
import sys

config_path, report_path = sys.argv[1], sys.argv[2]
try:
    with open(config_path, encoding="utf-8") as handle:
        config = json.load(handle)
    with open(report_path, encoding="utf-8") as handle:
        report = json.load(handle)
except FileNotFoundError as exc:
    raise SystemExit(f"ERROR: required evidence file missing: {exc.filename}")

checks = [
    ("firstTokenP99Ms", "firstTokenP99Ms", report.get("firstTokenP99Ms")),
    ("errorRate", "errorRateMax", report.get("errorRate")),
    ("streamCutRate", "unexpectedStreamCutRateMax", report.get("streamCutRate")),
]
thresholds = config.get("thresholds", {})
for metric, threshold_name, value in checks:
    limit = thresholds.get(threshold_name)
    if not isinstance(limit, (int, float)) or isinstance(limit, bool):
        raise SystemExit(f"ERROR: config threshold {threshold_name} is missing")
    if not isinstance(value, (int, float)) or isinstance(value, bool):
        raise SystemExit(f"ERROR: report metric {metric} is missing")
    if value > limit:
        raise SystemExit(f"ERROR: {metric}={value} exceeds {limit}")

if report.get("evidence") != "Real-model":
    raise SystemExit("ERROR: real-model report is not marked Real-model")
if report.get("requests", 0) <= 0:
    raise SystemExit("ERROR: real-model report has no requests")
for flag in ("failoverOk", "revocationBlockedBeforeUpstream", "rollbackKeptRevocation"):
    if report.get(flag) is not True:
        raise SystemExit(f"ERROR: required scene failed or missing: {flag}")

print(f"Production thresholds checked against {report_path}")
PY
