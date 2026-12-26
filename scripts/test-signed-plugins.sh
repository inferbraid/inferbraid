#!/bin/sh
# Run opt-in peer identity fixtures in disposable Linux containers only.
# Supply a locally approved image containing a POSIX shell and a private /run.
set -eu
: "${PLUGIN_TEST_IMAGE:?set PLUGIN_TEST_IMAGE to a local Linux image}"
export GOMAXPROCS="${GOMAXPROCS:-2}"
out=$(mktemp -d "$PWD/.plugin-test.XXXXXX")
trap 'rm -rf "$out"' EXIT
export CGO_ENABLED=0 GOOS=linux
run_suite() {
    go test -p 2 -c -o "$out/suite" "$1"
    docker run --rm --pull=never --network none --cpus=2 --memory=512m --pids-limit=80 \
        --cap-add SYS_PTRACE -e IB_TEST_INSTALL=1 -e GOMAXPROCS=2 \
        -v "$out/suite:/suite:ro" --entrypoint /suite "$PLUGIN_TEST_IMAGE" \
        -test.timeout=90s -test.v -test.run "$2"
}
run_suite ./internal/plugins/runtime/grpc '^Test(PinnedChannelSurvivesIdle|SignedInstallation|DeploymentApproval|ProtobufCallBound)$'
run_suite ./tests/integration '^TestSplitExternal'
run_suite ./tests/e2e/full '^Test(External|RestrictedSelect)'
