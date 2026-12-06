#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd "$(dirname "$0")" && pwd)"
exec python3 "${script_dir}/prod_gate.py" thresholds \
  "${1:?gate config is required}" \
  "${2:-tests/perf/out/REAL_MODEL_REPORT.json}" \
  "${3:-tests/upgrade/out/upgrade/UPGRADE_RECOVERY_REPORT.json}"
