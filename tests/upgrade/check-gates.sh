#!/usr/bin/env bash
# Negative controls use synthetic logs and a Docker stub that cannot start containers.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
reject() {
  if "$@" >"$tmp/output" 2>&1; then
    echo "Unexpected success: $1" >&2
    exit 1
  fi
}
check=scripts/check-test-passes.sh
printf 'PASS\n' >"$tmp/log"
reject "$check" "$tmp/log" TestRecoveryAdmission
printf '%s\n' '--- PASS: TestMixedUpgrade (0.00s)' '    --- PASS: TestMixedUpgrade/CP_A_DP_B_rejection (1.00s)' >"$tmp/log"
reject "$check" "$tmp/log" TestMixedUpgrade TestMixedUpgrade/CP_A_DP_B
"$check" "$tmp/log" TestMixedUpgrade TestMixedUpgrade/CP_A_DP_B_rejection
printf '%s\n' '    --- SKIP: TestMixedUpgrade/other (0.00s)' >>"$tmp/log"
reject "$check" "$tmp/log" TestMixedUpgrade
echo "PASS: zero matches, missing exact subtest and skipped case rejected"
cat >"$tmp/docker" <<'STUB'
#!/usr/bin/env bash
if [[ $1 == context && $2 == inspect ]]; then
  echo ssh://example.invalid
  exit 0
fi
touch "$STUB_CALLED"
exit 1
STUB
chmod +x "$tmp/docker"
export PATH="$tmp:$PATH" STUB_CALLED="$tmp/daemon"
unset DOCKER_CONTEXT DOCKER_HOST
reject env DOCKER_HOST=tcp://example.invalid:2375 tests/upgrade/recovery-admission.sh --backup
grep -q 'Expected a local Docker socket' "$tmp/output"
reject env DOCKER_CONTEXT=remote tests/upgrade/recovery-admission.sh --backup
grep -q 'Expected a local Docker socket' "$tmp/output"
[[ ! -e "$STUB_CALLED" ]]
echo "PASS: remote host and context refused before daemon access"
