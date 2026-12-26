#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"

version="${1:-${VERSION:-}}"
digest="${2:-${IMAGE_DIGEST:-}}"
output="${3:-dist/RELEASE_NOTES.md}"

if [[ -z "$version" || ! "$version" =~ ^[A-Za-z0-9._-]+$ ]]; then
  echo "ERROR: VERSION must be a valid release tag" >&2
  exit 1
fi
if [[ -z "$digest" || ! "$digest" =~ ^sha256:[0-9a-f]{64}$ ]]; then
  echo "ERROR: IMAGE_DIGEST must be sha256:<64 hex characters>" >&2
  exit 1
fi

mkdir -p "$(dirname "$output")"
template=deploy/core/RELEASE_NOTES.md
if [[ "$version" == v1.0.0 ]]; then
  template=deploy/core/RELEASE_NOTES.v1.0.0.md
fi
VERSION="$version" IMAGE_DIGEST="$digest" awk '
  {
    line = $0
    gsub(/\{\{VERSION\}\}/, ENVIRON["VERSION"], line)
    gsub(/\{\{IMAGE_DIGEST\}\}/, ENVIRON["IMAGE_DIGEST"], line)
    print line
  }
' "$template" >"$output"

if grep -q '{{' "$output"; then
  echo "ERROR: unresolved release-note placeholders in $output" >&2
  exit 1
fi

echo "Rendered release notes: $output"
