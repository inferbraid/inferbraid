#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"

buf="${BUF:-buf}"
baseline="${BUF_BREAKING_AGAINST:-}"

if [[ -z "$baseline" ]]; then
  echo "SKIP: API breaking check has no baseline. Set BUF_BREAKING_AGAINST (CI does this for pull requests)."
  exit 0
fi

echo "Checking API compatibility against $baseline"
"$buf" breaking api --against "$baseline"
