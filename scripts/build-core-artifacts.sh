#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"

go="${GO:-go}"
version="${VERSION:-dev}"
goos="${GOOS:-linux}"
goarch="${GOARCH:-amd64}"
name="inferbraid-${version}-${goos}-${goarch}"

if [[ ! "$version" =~ ^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$ ]]; then
  echo "ERROR: invalid artifact version" >&2
  exit 1
fi
if [[ "$version" == v* && ! -s dashboard/dist/index.html ]]; then
  echo "ERROR: build Dashboard assets before packaging a release" >&2
  exit 1
fi
if [[ "$version" == v* ]]; then
  commit="$(git rev-parse --verify HEAD)"
  status="$(git status --porcelain --untracked-files=normal)"
  if [[ -n "$status" ]]; then
    echo "ERROR: package a release from a clean checkout" >&2
    exit 1
  fi
fi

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
if [[ "$version" == v* ]]; then
  printf 'commit=%s\n' "$commit" >>"dist/$name.buildinfo"
  printf 'node=%s\nnpm=%s\n' "$(node -v)" "$(npm -v)" >>"dist/$name.buildinfo"
fi

echo "Built reproducible Core artifact: dist/$name"
