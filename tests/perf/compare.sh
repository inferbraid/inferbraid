#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
require_pass() {
    awk '
        {print}
        /^=== RUN   TestGatewayComparisonContainer$/ {runs++}
        /^--- PASS: TestGatewayComparisonContainer [(][0-9.]+s[)]$/ {passes++}
        /^--- (SKIP|FAIL):/ {bad=1}
        END {exit !(runs == 1 && passes == 1 && !bad)}
    '
}

if [[ ${1:-} == --self-test ]]; then
    run='=== RUN   TestGatewayComparisonContainer'
    pass='--- PASS: TestGatewayComparisonContainer (0.01s)'
    printf '%s\n' "$run" "$pass" PASS | require_pass >/dev/null
    for result in PASS "${pass/Container/Renamed}" "${pass/PASS/SKIP}" "${pass/PASS/FAIL}"; do
        if printf '%s\n' "$run" "$result" PASS | require_pass >/dev/null; then
            echo "Unexpected success for $result" >&2
            exit 1
        fi
    done
    exit 0
fi

endpoint=$(docker context inspect --format '{{.Endpoints.docker.Host}}')
if [[ "$endpoint" != unix://* || "${DOCKER_HOST:-$endpoint}" != unix://* ]]; then
    echo "A local Docker socket is required" >&2
    exit 1
fi
fixtures="$PWD/testdata/comparison"
tmp=$(mktemp -d "$PWD/.comparison.XXXXXXXX")
cid=
cleanup() {
    if [[ -n "$cid" ]]; then
        docker logs --tail 25 "$cid" >&2 || true
        docker rm -f "$cid" >/dev/null || true
    fi
    rm -rf "$tmp"
}
trap cleanup EXIT
trap 'exit 1' INT TERM
arch=$(docker version --format '{{.Server.Arch}}')
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$tmp/probe" .
mkdir "$tmp/testdata"
cp testdata/report_template.md "$tmp/testdata/"
chmod 755 "$tmp" "$tmp/testdata" "$tmp/probe"
chmod 644 "$tmp/testdata/report_template.md"
run_phase() {
    local gateway=$1 phase=$2 port=$3
    sed "s/PORT/$port/g" "$fixtures/$gateway.yaml" > "$tmp/gateway.yaml"
    chmod 644 "$tmp/gateway.yaml"
    echo "$gateway phase=$phase linux/$arch $image"
    cid=$(docker run -d --network none --cpus 1 --memory 1536m --pids-limit 256 \
        --cap-drop ALL --security-opt no-new-privileges \
        -v "$tmp:/comparison:ro" "${args[@]}")
    docker exec -w /comparison -e INFERBRAID_COMPARISON_PHASE="$phase" \
        -e INFERBRAID_COMPARISON_KEY="$key" -e INFERBRAID_PERF_REPORT_DIR=/tmp/report "$cid" \
        /comparison/probe -test.v -test.timeout=100s -test.run='^TestGatewayComparisonContainer$' | require_pass
    docker rm -f "$cid" >/dev/null
    cid=
}

if (( $# == 0 )); then set -- envoy apisix litellm; fi
for gateway in "$@"; do
    key=
    case "$gateway" in
        envoy)
            image=envoyproxy/ai-gateway-cli@sha256:efaa8b0bc8a3fd43131dbcadab98cb260bd17487a020f3ea0c5b6d9babb2522e
            args=("$image" run /comparison/gateway.yaml)
            ;;
        apisix)
            image=apache/apisix@sha256:1741a8e1186e5c39ea10e6b4fb3e682534d1705efb8328195de5b41ad0657380
            args=(-v "$fixtures/config.yaml:/usr/local/apisix/conf/config.yaml:ro"
                  -v "$tmp/gateway.yaml:/usr/local/apisix/conf/apisix.yaml:ro" "$image")
            ;;
        litellm)
            image=ghcr.io/berriai/litellm@sha256:77a5829661ef3bcf03ba661ce9e59668ceaab6e1d1dc6dc52b14811209c43110
            key="sk-$(openssl rand -hex 32)"
            args=(-e LITELLM_MASTER_KEY="$key" -e LITELLM_LOCAL_MODEL_COST_MAP=True "$image" --config /comparison/gateway.yaml --port 19080)
            ;;
        *) echo "Unknown gateway: $gateway" >&2; exit 2 ;;
    esac
    run_phase "$gateway" a 19081
    run_phase "$gateway" b 19082
done
