#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"

go="${GO:-go}"
version="${VERSION:-dev}"
goos="${GOOS:-linux}"
goarch="${GOARCH:-amd64}"
name="inferbraid-${version}-${goos}-${goarch}"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

build() {
  local output="$1"
  CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" \
    "$go" build -buildvcs=false -trimpath \
      -ldflags "-s -w -buildid= -X github.com/inferbraid/inferbraid/internal/version.Version=$version" \
      -o "$output" ./cmd/inferbraid
}

build "$tmp/first"
build "$tmp/second"
cmp "$tmp/first" "$tmp/second"

mkdir -p dist
install -m 0755 "$tmp/first" "dist/$name"
(
  cd dist
  sha256sum "$name" >"$name.sha256"
)
printf 'version=%s\ngo=%s\nplatform=%s/%s\n' \
  "$version" "$("$go" env GOVERSION)" "$goos" "$goarch" >"dist/$name.buildinfo"

echo "Built reproducible Core artifact: dist/$name"
