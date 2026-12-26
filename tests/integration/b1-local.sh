#!/usr/bin/env bash
# No host ports, inherited DSNs or persistent volumes.
set -euo pipefail
cd "$(dirname "$0")/../.."
case "${1:-all}" in
  r3) pattern='r3-expired|r3-lost|r3-revoke|r3-half' ;;
  r3-expired|r3-lost|r3-revoke|r3-half) pattern="$1" ;;
  all) pattern='continuous|forced|online|history|history-delete' ;;
  continuous|forced|online|history|history-delete) pattern="$1" ;;
  *) echo "Unknown scenario" >&2; exit 2 ;;
esac
case "${DOCKER_HOST:-$(docker context inspect --format '{{.Endpoints.docker.Host}}')}" in
  unix://*) ;;
  *) echo "A local Docker socket is required" >&2; exit 2 ;;
esac
work="$(mktemp -d)"
pg=
runner=
cleanup() {
  set +e
  if [[ -n "$runner" ]]; then docker rm -fv "$runner" >/dev/null; fi
  if [[ -n "$pg" ]]; then docker rm -fv "$pg" >/dev/null; fi
  rm -rf "$work"
}
trap cleanup EXIT
export GOPROXY=off GOOS=linux GOARCH="$(go env GOHOSTARCH)" CGO_ENABLED=0
# Compile two independent, standalone scorer installations outside the checkout.
for version in 1 2; do
  dir="$work/score-$version"
  bash scripts/plugin-tool.sh init stream-score "$dir"
  sed -e 's/Version: "v1",/Version: "v'"$version"'",/' -e "s|example/stream-score/1|example/stream-score/$version|" "$dir/main.go" > "$dir/variant"
  mv "$dir/variant" "$dir/main.go"
  (cd "$dir" && GOWORK=off go build -mod=readonly -o "$work/scorer-$version" .)
done
(
 cd examples/plugins/redis-rate-limit
 src="$PWD/gateway_probe_test.go"
 sed 's/LeaseTTLMS: 2600/LeaseTTLMS: 5000/;s/MaxRPM: 10,/MaxRPM: 100,/' "$src" > "$work/probe.go"
 printf '{"Replace":{"%s":"%s"}}' "$src" "$work/probe.go" > "$work/overlay.json"
 go test -overlay="$work/overlay.json" -c -o "$work/probe" .
)
go test -c -o "$work/b1" ./tests/integration
pg=$(docker run --pull=never -d --network none -e POSTGRES_HOST_AUTH_METHOD=trust -e POSTGRES_DB=b1 postgres:16 -c listen_addresses=127.0.0.1)
for i in {1..60}; do
  if docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres -d b1 >/dev/null; then break; fi
  sleep .25
done
runner=$(docker create --pull=never --network "container:$pg" -e IB_B1_LOCAL=1 -v "$work:/fixture:ro" --entrypoint /fixture/b1 redis:8.4-alpine -test.v -test.run "^TestB1Local$/^($pattern)$" -test.timeout 120s)
docker start -a "$runner"
exit "$(docker inspect -f '{{.State.ExitCode}}' "$runner")"
