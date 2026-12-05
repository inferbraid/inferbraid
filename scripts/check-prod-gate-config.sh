#!/usr/bin/env bash
set -euo pipefail

file="${1:-}"
version="${2:-}"
if [[ -z "$file" || ! -f "$file" ]]; then
  echo "ERROR: production gate config file is missing: $file" >&2
  exit 1
fi
if [[ -z "$version" ]]; then
  echo "ERROR: candidate version is required" >&2
  exit 1
fi

python3 - "$file" "$version" <<'PY'
import json
import sys

path, expected_version = sys.argv[1], sys.argv[2]
with open(path, encoding="utf-8") as handle:
    config = json.load(handle)

if config.get("gateVersion") != "production-gate-v1":
    raise SystemExit("ERROR: gateVersion must be production-gate-v1")
if config.get("candidateVersion") != expected_version:
    raise SystemExit("ERROR: candidateVersion must equal the release tag")

workload = config.get("workload", {})
thresholds = config.get("thresholds", {})
numeric = {
    "requestRateRps": workload.get("requestRateRps"),
    "concurrency": workload.get("concurrency"),
    "windowSeconds": workload.get("windowSeconds"),
    "longStreamShare": workload.get("longStreamShare"),
    "firstTokenP99Ms": thresholds.get("firstTokenP99Ms"),
    "errorRateMax": thresholds.get("errorRateMax"),
    "unexpectedStreamCutRateMax": thresholds.get("unexpectedStreamCutRateMax"),
    "rtoSecondsMax": thresholds.get("rtoSecondsMax"),
    "rpoSecondsMax": thresholds.get("rpoSecondsMax"),
}
for name, value in numeric.items():
    if not isinstance(value, (int, float)) or isinstance(value, bool) or value <= 0:
        raise SystemExit(f"ERROR: {name} must be a positive number")

for name in ("inputTokenLengths", "outputTokenLengths"):
    values = workload.get(name)
    if not isinstance(values, list) or len(values) != 2:
        raise SystemExit(f"ERROR: {name} must contain [min, max]")
    if any(not isinstance(v, int) or isinstance(v, bool) or v <= 0 for v in values):
        raise SystemExit(f"ERROR: {name} values must be positive integers")

print(f"Production gate config OK: {path}")
PY
