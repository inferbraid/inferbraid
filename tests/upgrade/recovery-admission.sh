#!/usr/bin/env bash
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
export GIT_NO_LAZY_FETCH=1 GOWORK=off GOPROXY=off GONOPROXY=none GOFLAGS=
export GOTOOLCHAIN="go$(awk '$1 == "go" {print $2; exit}' go.mod)"
dir=$(mktemp -d)
id=
target=
cleanup() {
  if [[ -n "$target" ]]; then docker stop "$target" >/dev/null; fi
  if [[ -n "$id" ]]; then docker stop "$id" >/dev/null; fi
  rm -rf "$dir"
}
trap cleanup EXIT
root=$PWD
source tests/upgrade/local-postgres.sh
pin_local_docker "$dir"
test_name=TestRecoveryAdmission
drivers=(mixed_test.go recovery_admission_test.go)
if [[ ${1:-} == --dp-crash ]]; then
  shift
  test_name=TestDPCrash
  drivers+=(dp_crash_test.go)
elif [[ ${1:-} == --cp-cutover ]]; then
  shift
  test_name=TestCPCutover
  drivers+=(cp_cutover_test.go)
fi
if [[ $# == 1 && $1 == --backup ]]; then
  test_name=TestPostgresBackupRevocationReplay
else
  if [[ $# != 2 || ! $1 =~ ^[0-9a-f]{40}$ || ! $2 =~ ^[0-9a-f]{40}$ ]]; then
    echo "usage: $0 [--dp-crash|--cp-cutover] B1_FULL_SHA B2_FULL_SHA" >&2
    exit 2
  fi
  b1=$1
  b2=$2
  for sha in "$b1" "$b2"; do
    [[ $(git cat-file -t "$sha") == commit ]] || { echo "expected local commit $sha" >&2; exit 2; }
  done
  tree=$(git merge-tree --write-tree "$b1" "$b2")
  echo "B1=$b1 B2=$b2 merged_tree=$tree"
  # Include the local drivers in the reported tree without touching the real index.
  test_tree=$(
    export GIT_INDEX_FILE="$dir/index"
    git read-tree "$tree"
    for driver in "${drivers[@]}"; do
      blob=$(git hash-object -w --no-filters "tests/upgrade/testdata/$driver")
      git update-index --add --cacheinfo "100644,$blob,tests/integration/$driver"
    done
    git write-tree
  )
  echo "test_tree=$test_tree"
  mkdir "$dir/src"
  git archive "$test_tree" | tar -x -C "$dir/src"
  cd "$dir/src"
  go test -mod=readonly -buildvcs=false -trimpath -c -o "$dir/drill" ./tests/integration
  digest=$(shasum -a 256 "$dir/drill" | cut -d' ' -f1)
  echo "drill_sha256=$digest"
fi
new_pg() {
  docker run --pull=never --rm -d --label inferbraid.recovery=b2 \
    -e POSTGRES_USER=drill -e POSTGRES_DB=b2_source -e POSTGRES_HOST_AUTH_METHOD=trust \
    -p 127.0.0.1::5432 postgres:16
}
wait_pg() {
  for i in $(seq 1 30); do
    docker exec "$1" pg_isready -h 127.0.0.1 -U drill -d b2_source && return 0
    sleep 1
  done
  return 1
}
id=$(new_pg)
wait_pg "$id"
if [[ $test_name == TestCPCutover ]]; then
  target=$(new_pg)
  wait_pg "$target"
  export INFERBRAID_TEST_TARGET_CONTAINER="$target"
fi
export INFERBRAID_TEST_RECOVERY_CONTAINER="$id"
export INFERBRAID_TEST_POSTGRES_DSN="postgres://drill@$(docker port "$id" 5432/tcp)/b2_source?sslmode=disable"
unset INFERBRAID_INTEGRATION_HELPER INFERBRAID_INTEGRATION_OPTIONS
expected=("$test_name")
if [[ $test_name == TestRecoveryAdmission ]]; then
  for name in missing_ledger missing_checkpoint ledger_only old_root wrong_ack caught_up; do
    expected+=("$test_name/$name")
  done
fi
if [[ $test_name == TestPostgresBackupRevocationReplay ]]; then
  INFERBRAID_REQUIRE_EXACT_RECOVERY=1 "${GO:-go}" test ./tests/upgrade -count=1 -v -run "^$test_name$" -timeout=2m
else
  "$dir/drill" -test.run "^$test_name$" -test.timeout=2m -test.v
fi 2>&1 | tee "$dir/results"
"$root/scripts/check-test-passes.sh" "$dir/results" "${expected[@]}"
