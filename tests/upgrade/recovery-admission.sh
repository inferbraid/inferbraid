#!/usr/bin/env bash
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
export GIT_NO_LAZY_FETCH=1 GOWORK=off GOPROXY=off GONOPROXY=none GOFLAGS=
export GOTOOLCHAIN="go$(awk '$1 == "go" {print $2; exit}' go.mod)"
b1=9f11ef7c74e990236b065301cd708d9e1185fc69
b2=35c8c7044bcad59d4631abea95aa0905653ed21d
tree=$(git merge-tree --write-tree "$b1" "$b2")
echo "B1=$b1 B2=$b2 tree=$tree"
dir=$(mktemp -d)
id=
cleanup() {
  if [[ -n "$id" ]]; then docker stop "$id" >/dev/null; fi
  rm -rf "$dir"
}
trap cleanup EXIT
git archive "$tree" | tar -x -C "$dir"
cp tests/upgrade/testdata/{mixed,recovery_admission}_test.go "$dir/tests/integration/"
cd "$dir"
go test -mod=readonly -buildvcs=false -trimpath -c -o "$dir/drill" ./tests/integration
shasum -a 256 "$dir/drill" | cut -d' ' -f1
id=$(docker run --pull=never --rm -d --label inferbraid.recovery=b2 \
  -e POSTGRES_USER=drill -e POSTGRES_DB=b2_source -e POSTGRES_HOST_AUTH_METHOD=trust \
  -p 127.0.0.1::5432 postgres:16)
for i in $(seq 1 30); do
  docker exec "$id" pg_isready -h 127.0.0.1 -U drill -d b2_source && break
  sleep 1
done
export INFERBRAID_TEST_RECOVERY_CONTAINER="$id"
export INFERBRAID_TEST_POSTGRES_DSN="postgres://drill@$(docker port "$id" 5432/tcp)/b2_source?sslmode=disable"
unset INFERBRAID_INTEGRATION_HELPER INFERBRAID_INTEGRATION_OPTIONS
"$dir/drill" -test.run '^TestRecoveryAdmission$' -test.timeout=2m -test.v
