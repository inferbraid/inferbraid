#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
buf="${BUF:-buf}"
protoc_gen_go="${PROTOC_GEN_GO:-protoc-gen-go}"
protoc_gen_go_grpc="${PROTOC_GEN_GO_GRPC:-protoc-gen-go-grpc}"

"$root/scripts/check-tool-version.sh" buf "$buf" "${BUF_VERSION:-1.47.2}"
"$root/scripts/check-tool-version.sh" protoc-gen-go "$protoc_gen_go" "${PROTOC_GEN_GO_VERSION:-1.36.10}"
"$root/scripts/check-tool-version.sh" protoc-gen-go-grpc "$protoc_gen_go_grpc" "${PROTOC_GEN_GO_GRPC_VERSION:-1.5.1}"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

for run in first second; do
  mkdir -p "$tmp/$run"
  cp -R "$root/api" "$tmp/$run/api"
  rm -rf "$tmp/$run/api/gen"
  (
    cd "$tmp/$run/api"
    "$buf" generate --template buf.gen.yaml
  )
done

if ! diff -ru "$tmp/first/api/gen" "$tmp/second/api/gen"; then
  echo "ERROR: Protobuf generation is not reproducible." >&2
  exit 1
fi

for binding in plugin.pb.go plugin_grpc.pb.go; do
  if ! diff -u "$tmp/first/api/gen/go/plugin/v1/$binding" "$root/api/plugin/v1/$binding"; then
    echo "ERROR: public plugin bindings differ from generated output." >&2
    exit 1
  fi
done

# Exercise the shipped checksum manifest against the exact public files.
# Never refresh the pins as part of a read-only verification.
scaffold="$tmp/standalone scorer"
"$root/scripts/plugin-tool.sh" init demo-score "$scaffold"
for binding in plugin.pb.go plugin_grpc.pb.go; do
  cmp "$tmp/first/api/gen/go/plugin/v1/$binding" "$scaffold/api/plugin/v1/$binding"
done

if [[ -d "$root/api/gen/go/plugin" ]] && find "$root/api/gen/go/plugin" -name '*.go' -print -quit | grep -q .; then
  echo "ERROR: api/gen/go/plugin is a second importable copy of api/plugin/v1." >&2
  exit 1
fi

# The public plugin package is api/plugin/v1. Keep the other generated
# snapshots, but do not leave a second Go package that registers the same
# plugin descriptor.
rm -rf "$tmp/first/api/gen/go/plugin"
if ! diff -ru "$root/api/gen" "$tmp/first/api/gen"; then
  echo "ERROR: checked-in Protobuf output under api/gen is stale; run make generate." >&2
  exit 1
fi

echo "Protobuf generation is reproducible and matches the checked-in bindings."
