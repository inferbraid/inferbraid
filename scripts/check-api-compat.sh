#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"

buf="${BUF:-buf}"
baseline="${BUF_BREAKING_AGAINST:-}"
frozen="$root/scripts/api-v1.baseline.binpb"

echo "Checking API compatibility against the frozen v1 descriptor"
"$buf" breaking api --against "$frozen"

if [[ -n "$baseline" ]]; then
  echo "Checking API compatibility against $baseline"
  "$buf" breaking api --against "$baseline"
fi
