#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"

mapfile -d '' files < <(
  find api cmd internal sdk tests \
    -type f -name '*.go' \
    -not -path '*/gen/*' \
    -print0
)

if ((${#files[@]} == 0)); then
  echo "No Go source files found."
  exit 0
fi

failures=()
while IFS= read -r file; do
  [[ -n "$file" ]] || continue
  failures+=("$file")
done < <(gofmt -l "${files[@]}")

if ((${#failures[@]} > 0)); then
  echo "ERROR: Go files need formatting; run gofmt on:" >&2
  printf '%s\n' "${failures[@]}" >&2
  exit 1
fi

echo "No new Go formatting differences."
