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
input_lengths="${INFERBRAID_INPUT_TOKEN_LENGTHS:?INFERBRAID_INPUT_TOKEN_LENGTHS is required}"
output_lengths="${INFERBRAID_OUTPUT_TOKEN_LENGTHS:?INFERBRAID_OUTPUT_TOKEN_LENGTHS is required}"
measure_window="${INFERBRAID_MEASURE_WINDOW_SECONDS:?INFERBRAID_MEASURE_WINDOW_SECONDS is required}"
measure_concurrency="${INFERBRAID_MEASURE_CONCURRENCY:?INFERBRAID_MEASURE_CONCURRENCY is required}"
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

echo "Checking versioned production thresholds"
./scripts/check-prod-gate-config.sh "$gate_file" "$version"

echo "Checking candidate report placeholders"
if grep -Eq 'TBD|TODO|REPLACE|__' "$report_file"; then
  echo "ERROR: candidate report contains unresolved placeholders" >&2
  exit 1
fi

export VERSION="$version"
export INFERBRAID_TEST_POSTGRES_DSN="$postgres_dsn"
export INFERBRAID_UPSTREAM_URL="$upstream_url"
export INFERBRAID_UPSTREAM_VERSION="$upstream_version"
export INFERBRAID_SECOND_UPSTREAM_URL="$second_upstream"
export INFERBRAID_MODEL="$model"
export INFERBRAID_UPSTREAM_KEY="$upstream_key"
export INFERBRAID_INPUT_TOKEN_LENGTHS="$input_lengths"
export INFERBRAID_OUTPUT_TOKEN_LENGTHS="$output_lengths"
export INFERBRAID_MEASURE_WINDOW_SECONDS="$measure_window"
export INFERBRAID_MEASURE_CONCURRENCY="$measure_concurrency"
export INFERBRAID_L7_DRAIN_URL="$l7_url"
export INFERBRAID_L7_BARRIER_TRIGGER="$l7_trigger"

REQUIRE_ENV=INFERBRAID_TEST_POSTGRES_DSN \
  ./scripts/run-required-go-test.sh postgres-store ./tests/store \
  -run '^TestPostgresStoreConsistency$'
REQUIRE_ENV=INFERBRAID_TEST_POSTGRES_DSN \
  ./scripts/run-required-go-test.sh postgres-split-mtls ./tests/integration \
  -run '^TestSplitDeploymentMTLSFailoverAndGatePostgres$'
REQUIRE_ENV=INFERBRAID_TEST_POSTGRES_DSN \
  ./scripts/run-required-go-test.sh upgrade-recovery ./tests/upgrade
REQUIRE_ENV='INFERBRAID_UPSTREAM_URL,INFERBRAID_UPSTREAM_VERSION,INFERBRAID_SECOND_UPSTREAM_URL,INFERBRAID_MODEL,INFERBRAID_UPSTREAM_KEY,INFERBRAID_INPUT_TOKEN_LENGTHS,INFERBRAID_OUTPUT_TOKEN_LENGTHS,INFERBRAID_MEASURE_WINDOW_SECONDS,INFERBRAID_MEASURE_CONCURRENCY' \
  ./scripts/run-required-go-test.sh real-model-candidate ./tests/perf \
  -run '^TestRealModelProductionCandidate$'
REQUIRE_ENV='INFERBRAID_L7_DRAIN_URL,INFERBRAID_L7_BARRIER_TRIGGER' \
  ./scripts/run-required-go-test.sh l7-http2-drain ./tests/upgrade \
  -run '^TestRealL7HTTP2NewStreamAfterBarrier$'

echo "Checking measured real-model values against $gate_file"
./scripts/check-prod-thresholds.sh "$gate_file" \
  "${INFERBRAID_REAL_MODEL_REPORT:-tests/perf/out/REAL_MODEL_REPORT.json}"

echo "Production candidate gates passed for $version"
echo "Evidence remains limited to the configured topology in $report_file."
