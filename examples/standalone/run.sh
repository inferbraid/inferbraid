#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
TMP_DIR="$(mktemp -d)"
MOCK_PID=""
GATEWAY_PID=""

cleanup() {
  if [[ -n "${GATEWAY_PID}" ]]; then kill "${GATEWAY_PID}" 2>/dev/null || true; fi
  if [[ -n "${MOCK_PID}" ]]; then kill "${MOCK_PID}" 2>/dev/null || true; fi
  wait "${GATEWAY_PID}" 2>/dev/null || true
  wait "${MOCK_PID}" 2>/dev/null || true
  rm -rf "${TMP_DIR}"
}
trap cleanup EXIT INT TERM

random_address() {
  python3 - <<'PY'
import socket
s = socket.socket()
s.bind(("127.0.0.1", 0))
print("%s:%d" % s.getsockname())
s.close()
PY
}

json_field() {
  local field="$1"
  python3 -c '
import json, sys
value = json.load(sys.stdin)
for part in sys.argv[1].split("."):
    value = value[part]
print(value)
' "${field}"
}

wait_health() {
  local url="$1"
  for _ in $(seq 1 100); do
    if curl --silent --fail "${url}" >/dev/null; then return; fi
    sleep 0.05
  done
  echo "timed out waiting for ${url}" >&2
  exit 1
}

admin_request() {
  local method="$1"
  local url="$2"
  local data="$3"
  curl --silent --show-error --fail \
    --request "${method}" \
    --header "Authorization: Bearer test-token" \
    --header "Content-Type: application/json" \
    --data "${data}" \
    "${url}"
}

MOCK_ADDR="$(random_address)"
DATA_ADDR="$(random_address)"
ADMIN_ADDR="$(random_address)"
MOCK_URL="http://${MOCK_ADDR}"
DATA_URL="http://${DATA_ADDR}"
ADMIN_URL="http://${ADMIN_ADDR}"

echo "version: $("${ROOT}/bin/inferbraid" version)"
echo "temp dir: ${TMP_DIR}"
echo "listeners: data=${DATA_ADDR} admin=${ADMIN_ADDR} upstream=${MOCK_ADDR}"

"${ROOT}/bin/mockopenai" --listen "${MOCK_ADDR}" >"${TMP_DIR}/mock.log" 2>&1 &
MOCK_PID=$!
"${ROOT}/bin/inferbraid" serve \
  --store "sqlite://${TMP_DIR}/inferbraid.db" \
  --listen "${DATA_ADDR}" \
  --admin-listen "${ADMIN_ADDR}" \
  --release-group standalone \
  --allow-loopback >"${TMP_DIR}/gateway.log" 2>&1 &
GATEWAY_PID=$!

wait_health "${MOCK_URL}/healthz"
wait_health "${ADMIN_URL}/healthz"
wait_health "${DATA_URL}/healthz"

MOCK_HEALTH="$(curl --silent --fail "${MOCK_URL}/healthz")"
echo "upstream instance id: $(json_field instanceId <<<"${MOCK_HEALTH}")"

ENTRY="$(admin_request PUT \
  "${ADMIN_URL}/admin/v1/namespaces/default/entries/chat" \
  '{"releaseGroup":"standalone","listener":"data","host":"chat.example.test","pathPrefix":"/","matchMode":"by_model","protocol":{"active":"openai-chat@builtin"},"primaryAuth":{"active":"api-key@builtin","config":{"keys":{"standalone-fake-key":"standalone-user"}}}}')"
ENTRY_REV="$(json_field meta.revision <<<"${ENTRY}")"

ROUTE="$(admin_request PUT \
  "${ADMIN_URL}/admin/v1/namespaces/default/entries/chat/routes/mock-gpt" \
  '{"model":"mock-gpt","operationId":"openai.chat","targets":[{"pool":"local-mock","weight":100}]}')"
ROUTE_REV="$(json_field meta.revision <<<"${ROUTE}")"

POOL="$(admin_request PUT \
  "${ADMIN_URL}/admin/v1/namespaces/default/pools/local-mock" \
  "{\"kind\":\"self_hosted\",\"protocol\":{\"active\":\"openai-chat@builtin\"},\"upstreamModel\":\"mock-local\",\"upstreamAuth\":\"none\",\"capabilities\":{\"operation\":\"openai.chat\",\"streaming\":\"true\"},\"staticEndpoints\":[{\"id\":\"mock-1\",\"generation\":\"1\",\"address\":\"${MOCK_URL}\",\"selectable\":true}]}")"
POOL_REV="$(json_field meta.revision <<<"${POOL}")"

SELECTIONS="[
  {\"namespace\":\"default\",\"kind\":\"Entry\",\"name\":\"chat\",\"revision\":\"${ENTRY_REV}\"},
  {\"namespace\":\"default\",\"kind\":\"ModelRoute\",\"name\":\"mock-gpt\",\"revision\":\"${ROUTE_REV}\"},
  {\"namespace\":\"default\",\"kind\":\"BackendPool\",\"name\":\"local-mock\",\"revision\":\"${POOL_REV}\"}
]"

PREVIEW="$(admin_request POST "${ADMIN_URL}/admin/v1/releases/preview" \
  "{\"requestId\":\"standalone-release-1\",\"releaseGroup\":\"standalone\",\"selections\":${SELECTIONS}}")"
echo "preview revision: $(json_field plan.revision <<<"${PREVIEW}")"

RELEASE="$(admin_request POST "${ADMIN_URL}/admin/v1/releases" \
  "{\"previewRef\":\"$(json_field previewRef <<<"${PREVIEW}")\",\"requestId\":\"standalone-release-1\",\"releaseGroup\":\"standalone\",\"selections\":${SELECTIONS}}")"
REVISION="$(json_field candidateRevision <<<"${RELEASE}")"
echo "release accepted: id=$(json_field id <<<"${RELEASE}") revision=${REVISION}"

for _ in $(seq 1 200); do
  STATUS="$(curl --silent --fail "${ADMIN_URL}/admin/v1/status")"
  echo "release progress: committed=$(json_field committedRevision <<<"${STATUS}") applied=$(json_field appliedRevision <<<"${STATUS}") admitted=$(json_field admitted <<<"${STATUS}")"
  if [[ "$(json_field appliedRevision <<<"${STATUS}")" == "${REVISION}" ]] &&
     [[ "$(json_field admitted <<<"${STATUS}")" == "True" ]]; then
    break
  fi
  sleep 0.05
done

curl --silent --show-error --fail \
  --header "Host: chat.example.test" \
  --header "Authorization: Bearer standalone-fake-key" \
  --header "Content-Type: application/json" \
  --data '{"model":"mock-gpt","messages":[{"role":"user","content":"standalone hello"}]}' \
  "${DATA_URL}/v1/chat/completions"
echo
