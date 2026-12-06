#!/usr/bin/env bash
set -euo pipefail

name="${1:?tool name is required}"
tool="${2:?tool command is required}"
expected="${3:?expected version is required}"

if ! command -v "$tool" >/dev/null 2>&1; then
  echo "ERROR: $name is required at version $expected, but '$tool' was not found." >&2
  exit 1
fi

case "$name" in
  go)
    actual="$("$tool" version | awk '{print $3}' | sed 's/^go//')"
    ;;
  golangci-lint)
    actual="$("$tool" version | awk 'NR == 1 {print $4}')"
    ;;
  buf)
    actual="$("$tool" --version | sed 's/^v//')"
    ;;
  protoc-gen-go | protoc-gen-go-grpc)
    actual="$("$tool" --version | awk '{print $NF}' | sed 's/^v//')"
    ;;
  *)
    echo "ERROR: unsupported version check for $name." >&2
    exit 2
    ;;
esac

if [[ "$actual" != "$expected" ]]; then
  echo "ERROR: $name version $expected is required; found ${actual:-unknown}." >&2
  exit 1
fi

echo "$name version $actual"
