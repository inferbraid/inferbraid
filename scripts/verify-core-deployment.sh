#!/usr/bin/env bash
# Verify a deployed release candidate from outside the cluster.
set -euo pipefail

version="${VERSION:-}"
admin_url="${ADMIN_URL:?ADMIN_URL is required}"
data_url="${DATA_URL:?DATA_URL is required}"
token="${ADMIN_TOKEN:?ADMIN_TOKEN is required}"
model="${MODEL:-mock-gpt}"
caller_key="${CALLER_KEY:-deployment-test-fake-key}"
host="${HOST_HEADER:-chat.example.test}"

if [[ -z "$version" || ! "$version" =~ ^[A-Za-z0-9._-]+$ ]]; then
  echo "ERROR: VERSION must be a valid release tag" >&2
  exit 1
fi

admin_request() {
  curl --fail --silent --show-error \
    --header "Authorization: Bearer ${token}" \
    --header "Content-Type: application/json" \
    --data "${2:-{\}}" "${admin_url}${1}"
}

ready="$(curl --fail --silent --show-error "${admin_url}/readyz")"
if [[ "$ready" != *'"status":"ready"'* ]]; then
  echo "ERROR: control plane readiness = $ready" >&2
  exit 1
fi

data_ready="$(curl --fail --silent --show-error "${data_url}/readyz")"
if [[ "$data_ready" != *'"ready":true'* ]]; then
  echo "ERROR: data plane readiness = $data_ready" >&2
  exit 1
fi

reported="$(admin_request /admin/v1/version)"
if [[ "$reported" != *"\"version\":\"${version}\""* ]]; then
  echo "ERROR: deployed version = $reported, want $version" >&2
  exit 1
fi

status="$(admin_request /admin/v1/status '')"
if [[ "$status" != *'"admitted":true'* ]]; then
  echo "ERROR: release group is not admitted: $status" >&2
  exit 1
fi

for stream in false true; do
  curl --fail --silent --show-error \
    --header "Host: ${host}" \
    --header "Authorization: Bearer ${caller_key}" \
    --header "Content-Type: application/json" \
    --data "{\"model\":\"${model}\",\"stream\":${stream},\"messages\":[{\"role\":\"user\",\"content\":\"deployment verification\"}]}" \
    "${data_url}/v1/chat/completions" >"/tmp/inferbraid-deploy-chat-${stream}.out"
done

echo "Deployment verification OK: version=${version} model=${model}"
echo "This check assumes published declarations are already admitted; it does not create them."
