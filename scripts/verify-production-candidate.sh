#!/usr/bin/env bash
# Required production-candidate gate. A missing dependency or skipped case fails.
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"

version="${INFERBRAID_RELEASE_VERSION:?INFERBRAID_RELEASE_VERSION is required}"
artifact_dir="${INFERBRAID_ARTIFACT_DIR:-dist}"
gate_file="${INFERBRAID_PERF_GATE_FILE:?INFERBRAID_PERF_GATE_FILE is required}"
report_file="${INFERBRAID_CANDIDATE_REPORT:?INFERBRAID_CANDIDATE_REPORT is required}"
postgres_dsn="${INFERBRAID_TEST_POSTGRES_DSN:?INFERBRAID_TEST_POSTGRES_DSN is required}"
upstream_url="${INFERBRAID_UPSTREAM_URL:?INFERBRAID_UPSTREAM_URL is required}"
upstream_version="${INFERBRAID_UPSTREAM_VERSION:?INFERBRAID_UPSTREAM_VERSION is required}"
second_upstream="${INFERBRAID_SECOND_UPSTREAM_URL:?INFERBRAID_SECOND_UPSTREAM_URL is required}"
model="${INFERBRAID_MODEL:?INFERBRAID_MODEL is required}"
upstream_key="${INFERBRAID_UPSTREAM_KEY:?INFERBRAID_UPSTREAM_KEY is required}"
l7_url="${INFERBRAID_L7_DRAIN_URL:?INFERBRAID_L7_DRAIN_URL is required}"
l7_trigger="${INFERBRAID_L7_BARRIER_TRIGGER:?INFERBRAID_L7_BARRIER_TRIGGER is required}"

for file in "$gate_file" "$report_file"; do
  if [[ ! -f "$file" ]]; then
    echo "ERROR: required file missing: $file" >&2
    exit 1
  fi
done

echo "Checking release artifacts for $version"
ARTIFACT_DIR="$artifact_dir" VERSION="$version" \
  INFERBRAID_EXPECTED_IMAGE_DIGEST="${INFERBRAID_IMAGE_DIGEST:-}" \
  ./scripts/check-release-artifacts.sh
artifact_dir="$(cd "$artifact_dir" && pwd)"
export INFERBRAID_TEST_CORE_BINARY="$artifact_dir/inferbraid-${version}-${GOOS:-linux}-${GOARCH:-amd64}"

echo "Checking versioned production thresholds"
mkdir -p "$root/tests/perf/out" "$root/tests/upgrade/out"
INFERBRAID_PERF_REPORT_DIR="$(mktemp -d "$root/tests/perf/out/production.XXXXXXXX")"
INFERBRAID_EVIDENCE_DIR="$(mktemp -d "$root/tests/upgrade/out/production.XXXXXXXX")"
export INFERBRAID_PERF_REPORT_DIR INFERBRAID_EVIDENCE_DIR
export INFERBRAID_PERF_GATE_FILE="$INFERBRAID_PERF_REPORT_DIR/PRODUCTION_GATE_CONFIG.json"
cp -- "$gate_file" "$INFERBRAID_PERF_GATE_FILE"
./scripts/check-prod-gate-config.sh "$INFERBRAID_PERF_GATE_FILE" "$version"
echo "Fresh model and recovery evidence: $INFERBRAID_PERF_REPORT_DIR and $INFERBRAID_EVIDENCE_DIR"

echo "Checking candidate report placeholders"
if grep -Eq 'TBD|TODO|REPLACE|__' "$report_file"; then
  echo "ERROR: candidate report contains unresolved placeholders" >&2
  exit 1
fi

export VERSION="$version" INFERBRAID_RELEASE_VERSION="$version"
export INFERBRAID_TEST_POSTGRES_DSN="$postgres_dsn"
export INFERBRAID_UPSTREAM_URL="$upstream_url"
export INFERBRAID_UPSTREAM_VERSION="$upstream_version"
export INFERBRAID_SECOND_UPSTREAM_URL="$second_upstream"
export INFERBRAID_MODEL="$model"
export INFERBRAID_UPSTREAM_KEY="$upstream_key"
export INFERBRAID_L7_DRAIN_URL="$l7_url"
export INFERBRAID_L7_BARRIER_TRIGGER="$l7_trigger"

REQUIRE_ENV=INFERBRAID_TEST_POSTGRES_DSN \
  ./scripts/run-required-go-test.sh postgres-store ./tests/store \
  -run '^TestPostgresStoreConsistency$'
REQUIRE_ENV=INFERBRAID_TEST_POSTGRES_DSN \
  ./scripts/run-required-go-test.sh postgres-split-mtls ./tests/integration \
  -run '^TestSplitDeploymentMTLSFailoverAndGatePostgres$'
make test-upgrade-required test-backup-required
REQUIRE_ENV='INFERBRAID_UPSTREAM_URL,INFERBRAID_UPSTREAM_VERSION,INFERBRAID_SECOND_UPSTREAM_URL,INFERBRAID_MODEL,INFERBRAID_UPSTREAM_KEY,INFERBRAID_RELEASE_VERSION,INFERBRAID_PERF_GATE_FILE,INFERBRAID_TEST_CORE_BINARY' \
  ./scripts/run-required-go-test.sh real-model-candidate ./tests/perf \
  -run '^TestRealModelProductionCandidate$'
REQUIRE_ENV='INFERBRAID_L7_DRAIN_URL,INFERBRAID_L7_BARRIER_TRIGGER' \
  ./scripts/run-required-go-test.sh l7-http2-drain ./tests/upgrade \
  -run '^TestRealL7HTTP2NewStreamAfterBarrier$'

echo "Checking measured evidence against $INFERBRAID_PERF_GATE_FILE"
./scripts/check-prod-thresholds.sh "$INFERBRAID_PERF_GATE_FILE" \
  "$INFERBRAID_PERF_REPORT_DIR/REAL_MODEL_REPORT.json" \
  "$INFERBRAID_EVIDENCE_DIR/UPGRADE_RECOVERY_REPORT.json"

echo "Production candidate gates passed for $version"
echo "Evidence remains limited to the configured topology in $report_file."
