#!/bin/sh
# Run from the repository root. Never use these shared-VM samples as anchors.
set -eu
out=$(mktemp -d)
echo "Evidence: $out"
export GOCACHE="$out/cache" GOPROXY=off GOMAXPROCS=3
GOOS=linux GOARCH="$(docker info --format '{{.Architecture}}' | sed 's/aarch64/arm64/;s/x86_64/amd64/')" \
  CGO_ENABLED=0 go test -mod=readonly -c -o "$out/perf" ./tests/perf
mkdir "$out/results"
docker stats --no-stream --format '{{.CPUPerc}}' >"$out/competition"
cat "$out/competition"
image=$(docker image inspect --format '{{.Id}}' "${P1_IMAGE:-python:3.12-slim}")
echo "$image"
docker run --rm --network none --cpuset-cpus "${P1_CPUS:-8-9}" --cpus 2 --memory 2g \
  -v "$out/perf:/perf:ro" -v "$PWD/tests/perf/p1:/suite:ro" \
  -v "$PWD/tests/perf/testdata:/testdata:ro" -v "$out/results:/results" \
  "$image" sh -ec '/perf -test.run "TestP0|TestBaseline"; python -B /suite/smoke.py'
