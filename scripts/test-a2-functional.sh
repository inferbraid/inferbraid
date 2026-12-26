#!/usr/bin/env bash
# Run the single-DP functional fixtures. Keep the Redis stream in one process.
set -euo pipefail
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
git rev-parse HEAD HEAD^{tree}
go version
go test -count=1 -v ./internal/app ./internal/control/admin \
  -run '^Test(ReleaseScopeHTTP|MachineInventoryHTTP|BrowserSnapshot|SnapshotRespectsNamespaceGrant)$'
(cd operator && go test -count=1 -v ./internal/manager ./cmd/operator \
  -run '^Test(AggregateAdmission|ControllerPublishesAndWatchesWithoutGuessingSourceOrAdmission)$')
(cd dashboard && npm test -- Publish.contract ReleaseLink)
bash examples/plugins/redis-rate-limit/test-gateways.sh
run_fixture() {
  local pkg=$1 cases=$2
  CGO_ENABLED=0 GOOS=linux GOARCH="$(go env GOHOSTARCH)" go test -c -o "$work/fixture" "$pkg"
  docker run --rm --network none -v "$work/fixture:/fixture:ro" --entrypoint /fixture \
    redis:8.4-alpine -test.v -test.timeout 90s -test.run "^Test($cases)$" | tee "$work/result"
  local name
  for name in ${cases//|/ }; do
    grep -Fq -- "--- PASS: Test$name (" "$work/result" || { echo "Missing evidence for Test$name" >&2; return 1; }
  done
}
run_fixture ./internal/dataplane/httpserver 'ObserverIsolationUDS|ObserverSharedDomainsUDS'
run_fixture ./tests/e2e/full 'ExternalProtobufL2PickWithAggregatedScoresAndPlanFailClosed|ExternalSingleConfig|ExternalGovernanceThroughGateway'
run_fixture ./tests/e2e 'ConfiguredGatewayHardRevocation'
