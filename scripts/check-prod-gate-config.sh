#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd "$(dirname "$0")" && pwd)"
exec python3 "${script_dir}/prod_gate.py" config \
  "${1:?gate config is required}" "${2:?candidate version is required}"
