#!/usr/bin/env bash
# Run two combined gateways with separate plugins in one network-isolated container.
set -euo pipefail
cd "$(dirname "$0")/../../.."
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
export GOOS=linux GOARCH="$(go env GOHOSTARCH)" CGO_ENABLED=0
# Compile two independent, standalone scorer installations outside the checkout.
for version in 1 2; do
  dir="$work/score-$version"
  bash scripts/plugin-tool.sh init stream-score "$dir"
  sed -e 's/Version: "v1",/Version: "v'"$version"'",/' -e "s|example/stream-score/1|example/stream-score/$version|" "$dir/main.go" > "$dir/variant"
  mv "$dir/variant" "$dir/main.go"
  (cd "$dir" && GOWORK=off go build -mod=readonly -o "$work/scorer-$version" .)
done
(cd examples/plugins/redis-rate-limit && go build -o "$work/rrl" . && go test -c -o "$work/probe" .)
go test -c -o "$work/full.test" ./tests/e2e/full
previous="${IB_PREVIOUS_RRL:-$work/rrl}"
docker run --rm --network none -e IB_REDIS_E2E=1 \
  -v "$work/scorer-1:/score1:ro" -v "$work/scorer-2:/score2:ro" \
  -v "$work/probe:/probe:ro" -v "$previous:/previous:ro" -v "$work/rrl:/rrl:ro" -v "$work/full.test:/full:ro" \
  --entrypoint /full redis:8.4-alpine \
  -test.run '^Test(SharedRedisGateways|RedisStreamAcrossRelease)$' -test.v -test.timeout 45s
