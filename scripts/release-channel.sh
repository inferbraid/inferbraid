#!/usr/bin/env bash
# Only a newly created canonical final tag can enter the write-capable job.
set -euo pipefail
export LC_ALL=C
number='(0|[1-9][0-9]*)'
if [[ "${GITHUB_REF:-}" == "refs/tags/${GITHUB_REF_NAME:-}" &&
      "${GITHUB_REF_NAME:-}" =~ ^v$number\.$number\.$number$ &&
      ${#GITHUB_REF_NAME} -le 128 &&
      "${TAG_CREATED:-}" == true && "${TAG_DELETED:-}" == false &&
      "${TAG_FORCED:-}" == false ]]; then
  echo "publish=true"
else
  echo "publish=false"
fi
