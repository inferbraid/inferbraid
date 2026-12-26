#!/usr/bin/env bash
# Run a Go suite as a required gate: missing dependencies, skips, or zero tests fail.
set -euo pipefail

name="${1:?required suite name is required}"
shift
if [[ $# -eq 0 ]]; then
  echo "ERROR: no go test arguments supplied for $name" >&2
  exit 1
fi

if [[ -n "${REQUIRE_ENV:-}" ]]; then
  IFS=',' read -r -a required_envs <<<"$REQUIRE_ENV"
  for variable in "${required_envs[@]}"; do
    variable="${variable// /}"
    [[ -n "$variable" ]] || continue
    if [[ -z "${!variable:-}" ]]; then
      echo "ERROR: $name requires $variable" >&2
      exit 1
    fi
  done
fi

go_bin="${GO:-go}"
output="$(mktemp)"
trap 'rm -f "$output"' EXIT

echo "Required gate: $name"
if ! "$go_bin" test -count=1 -v "$@" 2>&1 | tee "$output"; then
  echo "ERROR: $name failed" >&2
  exit 1
fi

if grep -Eq '^(---|[[:space:]]+---) SKIP:' "$output"; then
  echo "ERROR: $name contains skipped required cases; a skip is not a pass" >&2
  exit 1
fi

# Package-level PASS and "ok" also appear when no test case passed.
if grep -q 'testing: warning: no tests to run' "$output" ||
   ! grep -Eq '^[[:blank:]]*--- PASS: (Test|Example|Fuzz)[^[:space:]]* \([0-9]+\.[0-9]+s\)$' "$output"; then
  echo "ERROR: $name executed zero tests" >&2
  exit 1
fi

if [[ -n ${REQUIRED_CASES:-} ]]; then
  read -r -a cases <<< "$REQUIRED_CASES"
  "$(dirname "$0")/check-test-passes.sh" "$output" "${cases[@]}"
fi

echo "Required gate passed: $name"
