#!/usr/bin/env bash
# Run only in an isolated environment. This executes generated plugin code.
set -euo pipefail
tool="$(cd "$(dirname "$0")" && pwd)/plugin-tool.sh"
work="$(mktemp -d "${TMPDIR:-/tmp}/ib.XXXXXX")"
pid=""
cleanup() {
  if [[ -n "$pid" ]]; then kill -KILL "$pid" 2>/dev/null || true; fi
  if [[ -d "$work/mod" ]]; then chmod -R u+w "$work/mod"; fi
  rm -rf -- "$work"
}
trap cleanup EXIT
export TMPDIR="$work" GOWORK=off
export PATH="$(go env GOROOT)/bin:$PATH"
export GOTOOLCHAIN=local GOMODCACHE="$work/mod" GOCACHE="$work/cache"
reject() {
  if "$@"; then echo "Unexpected success: $*" >&2; exit 1; fi
}
cd "$work"
mkdir 'empty dir'
ln -s 'empty dir' alias
reject "$tool" init demo-score alias/
"$tool" init demo-score 'empty dir'
reject "$tool" init demo-score 'empty dir'
"$tool" validate 'empty dir'
"$tool" test 'empty dir'
cd 'empty dir'
cp api.sha256 ../pins
head -n 1 ../pins > api.sha256
reject "$tool" validate .
cat ../pins ../pins > api.sha256
reject "$tool" validate .
mv api.sha256 ../invalid-pins
reject "$tool" test .
mv ../pins api.sha256
for binding in api/plugin/v1/plugin{,_grpc}.pb.go; do
  cp "$binding" ../original
  echo '// checksum drift' >> "$binding"
  reject "$tool" validate .
  mv ../original "$binding"
done
reject grep 'replace' go.mod
go list -mod=readonly -deps -test ./... > ../deps
reject grep -E '^github.com/inferbraid/inferbraid/(internal|api)/' ../deps
go build -o ../plugin .
go test -race -timeout 30s ./...
echo keep > ../occupied
ln -s occupied ../link
ln -s absent ../dangling
for path in occupied link dangling; do
  reject ../plugin -socket "$work/$path"
done
[[ $(cat ../occupied) == keep && -L ../link && -L ../dangling && ! -e ../absent ]]
mkdir -m 755 ../public
reject ../plugin -socket "$work/public/rpc"
../plugin > ../address &
pid=$!
for ((i=0; i<200; i++)); do
  [[ -s ../address ]] && break
  sleep .02
done
socket="$(cat ../address)"
[[ -S "$socket" ]]
reject ../plugin -socket "$socket"
kill -TERM "$pid"
for ((i=0; i<200; i++)); do
  kill -0 "$pid" 2>/dev/null || break
  sleep .02
done
if kill -0 "$pid" 2>/dev/null; then echo "Stop timed out" >&2; exit 1; fi
wait "$pid"
pid=""
[[ ! -e "$socket" && ! -d "$(dirname "$socket")" ]]
sed 's/score.Score = 1/score.Score = -1/' main.go > broken
mv broken main.go
reject "$tool" test .
echo 'invalid Go' >> main.go
reject "$tool" validate .
echo 'Plugin tooling checks passed'
