#!/usr/bin/env bash
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
export GIT_NO_LAZY_FETCH=1 GOWORK=off GOPROXY=off GONOPROXY=none GOFLAGS=
export GOTOOLCHAIN="go$(awk '$1 == "go" {print $2; exit}' go.mod)"
export MIXED_EXPECT_REJECTION=0
if [[ ${1:-} == --expect-rejection ]]; then
  export MIXED_EXPECT_REJECTION=1
  shift
fi
if [[ $# != 2 && $# != 6 ]]; then
  echo "usage: $0 [--expect-rejection] SHA_A SHA_B [BINARY_A SHA256_A BINARY_B SHA256_B]" >&2
  exit 2
fi
prepare() {
  local label=$1 sha=$2 file=$dir/$1 digest
  [[ $sha =~ ^[0-9a-f]{40}$ ]] || { echo "full commit SHA required" >&2; exit 2; }
  if [[ $# == 4 ]]; then
    [[ $4 =~ ^[0-9a-f]{64}$ && -f $3 && -x $3 ]] || exit 2
    cp -- "$3" "$file"
  else
    mkdir "$file.src"
    git archive "$sha" | tar -x -C "$file.src"
    (cd "$file.src" && go test -mod=readonly -trimpath -buildvcs=false -c -o "$file" ./tests/integration)
  fi
  digest=$(shasum -a 256 "$file" | cut -d' ' -f1)
  [[ $# == 2 || $digest == "$4" ]] || { echo "digest mismatch: $label" >&2; exit 2; }
  echo "$label commit=$sha sha256=$digest"
  export "MIXED_$label=$file"
}
if [[ $# == 2 ]]; then
  prepare A "$1"
  prepare B "$2"
else
  prepare A "$1" "$3" "$4"
  prepare B "$2" "$5" "$6"
fi
# Add only the driver to the current integration test package. Neither candidate
# is patched. Both execute their own TestInferBraidProcess entry point.
python3 - "$dir/overlay.json" <<'PY'
import json, pathlib, sys
root = pathlib.Path.cwd()
with open(sys.argv[1], "w") as f:
    json.dump({"Replace": {str(root/"tests/integration/mixed_upgrade_test.go"):
                           str(root/"tests/upgrade/testdata/mixed_test.go")}}, f)
PY
go test -mod=readonly -overlay="$dir/overlay.json" ./tests/integration \
  -run '^TestMixedUpgrade$' -count=1 -timeout=2m -v 2>&1 | tee "$dir/results"
expected=(TestMixedUpgrade)
if [[ $MIXED_EXPECT_REJECTION == 1 ]]; then
  expected+=(TestMixedUpgrade/CP_A_DP_B_rejection)
else
  expected+=(TestMixedUpgrade/CP_A_DP_B TestMixedUpgrade/CP_B_DP_A)
fi
scripts/check-test-passes.sh "$dir/results" "${expected[@]}"
