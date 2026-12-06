#!/usr/bin/env bash
set -euo pipefail

name="${1:?suite name is required}"
path="${2:?suite path is required}"
command="${3:?suite command is required}"

if [[ ! -e "$path" ]]; then
  echo "SKIP: $name is not implemented; expected '$path'."
  exit 0
fi

echo "Running $name: $command"
exec bash -c "$command"
