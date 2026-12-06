#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"

version="${VERSION:-}"
if [[ -z "$version" || ! "$version" =~ ^[A-Za-z0-9._-]+$ ]]; then
  echo "ERROR: VERSION must be a valid release/OCI tag" >&2
  exit 1
fi

dist="${ARTIFACT_DIR:-dist}"
goos="${GOOS:-linux}"
goarch="${GOARCH:-amd64}"
binary="inferbraid-${version}-${goos}-${goarch}"

for file in "$binary" "$binary.sha256" "$binary.buildinfo"; do
  if [[ ! -f "$dist/$file" ]]; then
    echo "ERROR: missing $dist/$file" >&2
    exit 1
  fi
done

(cd "$dist" && sha256sum -c "${binary}.sha256")

actual="$("$dist/$binary" version)"
if [[ "$actual" != "$version" ]]; then
  echo "ERROR: binary version=$actual, want $version" >&2
  exit 1
fi

grep -q "^version=${version}$" "$dist/$binary.buildinfo"

if [[ -n "${INFERBRAID_EXPECTED_IMAGE_DIGEST:-}" ]]; then
  if [[ ! "$INFERBRAID_EXPECTED_IMAGE_DIGEST" =~ ^sha256:[0-9a-f]{64}$ ]]; then
    echo "ERROR: INFERBRAID_EXPECTED_IMAGE_DIGEST is malformed" >&2
    exit 1
  fi
  digest_file="${INFERBRAID_IMAGE_DIGEST_FILE:-$dist/core-image-${version}.digest}"
  if [[ ! -f "$digest_file" ]] ||
     [[ "$(tr -d '\r\n' <"$digest_file")" != "$INFERBRAID_EXPECTED_IMAGE_DIGEST" ]]; then
    echo "ERROR: published image digest does not match $INFERBRAID_EXPECTED_IMAGE_DIGEST" >&2
    exit 1
  fi
fi

echo "Release artifacts verified for $version"
