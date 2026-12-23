#!/usr/bin/env bash
# Use the real combined gateway, Admin API and two plugin processes. The
# fixture holds the stream before its final frame instead of relying on sleeps.
set -euo pipefail
cd "$(dirname "$0")/../../.."
work="$(mktemp -d /tmp/inferbraid-rrl.XXXXXX)"
trap 'rm -rf -- "$work"' EXIT
export GOOS=linux GOARCH="$(go env GOHOSTARCH)" CGO_ENABLED=0
(cd examples/plugins/redis-rate-limit && go build -o "$work/limiter" .)
go test -c -o "$work/gateway.test" ./tests/e2e/full
args=(-test.run '^TestRateLimitDelivery$' -test.v -test.timeout 60s)
if [[ "$(uname -s)" == Linux ]]; then
  IB_LIMITER_BINARY="$work/limiter" "$work/gateway.test" "${args[@]}"
else
  docker run --rm --network none -v "$work:/demo:ro" -e IB_LIMITER_BINARY=/demo/limiter \
    alpine:latest /demo/gateway.test "${args[@]}"
fi
