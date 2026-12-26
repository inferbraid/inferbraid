#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"

version="${VERSION:-dev}"
goos="${GOOS:-linux}"
goarch="${GOARCH:-amd64}"
repository="${IMAGE_REPOSITORY:-ghcr.io/inferbraid/inferbraid/core}"
image="${repository}:${version}"
artifact="inferbraid-${version}-${goos}-${goarch}"

if [[ ! "$version" =~ ^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$ || "$version" == latest || "$version" == stable ]]; then
  echo "ERROR: VERSION must be a valid OCI tag other than latest or stable" >&2
  exit 1
fi

if [[ "${DRY_RUN:-0}" == "1" ]]; then
  echo "DRY RUN (not build evidence): require dist/$artifact and dist/$artifact.sha256"
  echo "DRY RUN (not build evidence): docker build --load --platform $goos/$goarch --file deploy/core/Dockerfile --build-arg VERSION=$version --build-arg BINARY=dist/$artifact --tag $image ."
  exit 0
fi

if [[ ! -f "dist/$artifact" ]]; then
  GO="${GO:-go}" VERSION="$version" GOOS="$goos" GOARCH="$goarch" \
    ./scripts/build-core-artifacts.sh
fi

if [[ ! -f "dist/$artifact.sha256" ]]; then
  echo "ERROR: missing dist/$artifact.sha256" >&2
  exit 1
fi
(cd dist && sha256sum -c "${artifact}.sha256")

build_args=(
  build
  --load
  --platform "$goos/$goarch"
  --file deploy/core/Dockerfile
  --build-arg "VERSION=$version"
  --build-arg "BINARY=dist/$artifact"
  --tag "$image"
  .
)

command -v docker >/dev/null || { echo "ERROR: docker is required" >&2; exit 1; }
docker "${build_args[@]}"

image_id="$(docker image inspect "$image" --format '{{.Id}}')"
printf 'version=%s\nimage=%s\nimageId=%s\nbinary=%s\n' \
  "$version" "$image" "$image_id" "$artifact" >"dist/core-image-${version}.buildinfo"

if [[ "${SAVE_IMAGE:-1}" == "1" ]]; then
  archive="dist/inferbraid-core-image-${version}.tar"
  docker save --output "$archive" "$image"
  (cd dist && sha256sum "$(basename "$archive")" >"$(basename "$archive").sha256")
fi

echo "Built Core image: $image ($image_id)"
