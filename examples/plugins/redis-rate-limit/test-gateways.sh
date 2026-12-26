#!/usr/bin/env bash
# Run two combined gateways with separate plugins in one network-isolated container.
set -euo pipefail
cd "$(dirname "$0")/../../.."
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
export GOOS=linux GOARCH="$(go env GOHOSTARCH)" CGO_ENABLED=0
(cd examples/plugins/redis-rate-limit && go build -o "$work/rrl" . && go test -c -o "$work/probe" .)
go test -c -o "$work/full.test" ./tests/e2e/full
previous="${IB_PREVIOUS_RRL:-$work/rrl}"
docker run --rm --network none -e IB_REDIS_E2E=1 \
  -v "$work/probe:/probe:ro" -v "$previous:/previous:ro" -v "$work/rrl:/rrl:ro" -v "$work/full.test:/full:ro" \
  --entrypoint /full redis:8.4-alpine \
  -test.run '^Test(SharedRedisGateways|RedisStreamAcrossRelease)$' -test.v -test.timeout 45s
