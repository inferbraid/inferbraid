#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"

version="${VERSION:-}"
repository="${IMAGE_REPOSITORY:-ghcr.io/inferbraid/inferbraid/core}"
digest="${IMAGE_DIGEST:-}"
out="${OUTPUT_DIR:-dist/core-deploy-${version:-unversioned}}"

if [[ -n "$digest" ]]; then
  if [[ ! "$digest" =~ ^sha256:[0-9a-f]{64}$ ]]; then
    echo "ERROR: IMAGE_DIGEST must be sha256:<64 hex characters>" >&2
    exit 1
  fi
  image="${repository}@${digest}"
else
  if [[ -z "$version" || ! "$version" =~ ^[A-Za-z0-9._-]+$ ]]; then
    echo "ERROR: set VERSION to a valid OCI tag, or set IMAGE_DIGEST" >&2
    exit 1
  fi
  image="${repository}:${version}"
fi

mkdir -p "$out"
for source in deploy/core/*.yaml; do
  target="$out/$(basename "$source")"
  sed "s|IMAGE_PLACEHOLDER|${image}|g" "$source" >"$target"
done
cp deploy/core/README.md "$out/README.md"

if grep -R "IMAGE_PLACEHOLDER" "$out" >/dev/null 2>&1; then
  echo "ERROR: rendered manifests still contain IMAGE_PLACEHOLDER" >&2
  exit 1
fi

printf 'image=%s\noutput=%s\n' "$image" "$out"
