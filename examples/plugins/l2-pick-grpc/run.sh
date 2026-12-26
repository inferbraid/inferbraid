#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
cd "${ROOT}"
# Keep Unix socket paths short, even with a long TMPDIR.
WORK="$(mktemp -d /tmp/inferbraid-l2pick.XXXXXX)"
PIDS=()

cleanup() {
  local result=$?
  if ((${#PIDS[@]})); then
    kill "${PIDS[@]}" 2>/dev/null || true
    wait "${PIDS[@]}" 2>/dev/null || true
  fi
  if ((result != 0)); then
    for service in core scorer picker first preferred; do
      if [[ -s "${WORK}/${service}.log" ]]; then
        printf '\n%s:\n' "${service}" >&2
        cat "${WORK}/${service}.log" >&2
      fi
    done
  fi
  rm -rf -- "${WORK}"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

local_http() {
  curl --noproxy '*' --silent --show-error --fail --max-time 2 "$@"
}

wait_until() {
  local target="$1"
  shift
  local deadline=$((SECONDS + 10))
  while ((SECONDS < deadline)); do
    if "$@" >/dev/null 2>&1; then return; fi
    sleep 0.05
  done
  printf 'Timed out waiting for %s\n' "${target}" >&2
  return 1
}

json_field() {
  python3 -c '
import json, sys
value = json.load(sys.stdin)
for key in sys.argv[1].split("."):
    value = value[key]
print(value)
' "$1"
}

admin() {
  local method="$1" path="$2"
  shift 2
  local_http --request "${method}" --header 'Authorization: Bearer test-token' \
    --header 'Content-Type: application/json' "$@" "${ADMIN_URL}${path}"
}

admitted() {
  admin GET /admin/v1/status | python3 -c '
import json, sys
status = json.load(sys.stdin)
revision = sys.argv[1]
sys.exit(not (status["committedRevision"] == status["appliedRevision"] == revision and status["admitted"]))
' "$1"
}

go build -mod=readonly -o "${WORK}/" \
  ./cmd/inferbraid ./cmd/mockopenai \
  ./examples/plugins/l2-score-grpc ./examples/plugins/l2-pick-grpc

ADDRESSES="$(python3 - <<'PY'
import contextlib, socket
with contextlib.ExitStack() as stack:
    addresses = []
    for _ in range(4):
        listener = stack.enter_context(socket.socket())
        listener.bind(("127.0.0.1", 0))
        addresses.append("127.0.0.1:%d" % listener.getsockname()[1])
    print(*addresses)
PY
)"
read -r FIRST_ADDR PREFERRED_ADDR DATA_ADDR ADMIN_ADDR <<<"${ADDRESSES}"
ADMIN_URL="http://${ADMIN_ADDR}"
SCORE_SOCKET="${WORK}/demo-score-v1.sock"
PICK_SOCKET="${WORK}/demo-pick-v1.sock"
CATALOG="${WORK}/plugins.json"
NS="/admin/v1/namespaces/default"
cat >"${CATALOG}" <<JSON
[
  {
    "name": "demo-score",
    "version": "v1",
    "implementationId": "example/l2-score-grpc/1",
    "category": "l2",
    "stages": ["Score"],
    "socket": "${SCORE_SOCKET}"
  },
  {
    "name": "demo-pick",
    "version": "v1",
    "implementationId": "example/l2-pick-grpc/1",
    "category": "l2",
    "stages": ["Pick"],
    "socket": "${PICK_SOCKET}"
  }
]
JSON

"${WORK}/mockopenai" --listen "${FIRST_ADDR}" >"${WORK}/first.log" 2>&1 &
PIDS+=("$!")
"${WORK}/mockopenai" --listen "${PREFERRED_ADDR}" >"${WORK}/preferred.log" 2>&1 &
PIDS+=("$!")
"${WORK}/l2-score-grpc" --socket "${SCORE_SOCKET}" >"${WORK}/scorer.log" 2>&1 &
PIDS+=("$!")
"${WORK}/l2-pick-grpc" --socket "${PICK_SOCKET}" >"${WORK}/picker.log" 2>&1 &
PIDS+=("$!")
"${WORK}/inferbraid" serve --store "sqlite://${WORK}/inferbraid.db" \
  --listen "${DATA_ADDR}" --admin-listen "${ADMIN_ADDR}" --admin-token test-token \
  --release-group pick-demo --allow-loopback --disable-dashboard \
  --development-plugins --plugin-catalog-file "${CATALOG}" >"${WORK}/core.log" 2>&1 &
PIDS+=("$!")

wait_until "${SCORE_SOCKET}" test -S "${SCORE_SOCKET}"
wait_until "${PICK_SOCKET}" test -S "${PICK_SOCKET}"
wait_until "first mock" local_http "http://${FIRST_ADDR}/healthz"
wait_until "preferred mock" local_http "http://${PREFERRED_ADDR}/healthz"
wait_until "Admin API" local_http "${ADMIN_URL}/healthz"
wait_until "data plane" local_http "http://${DATA_ADDR}/healthz"

SCORE_PLUGIN="$(admin PUT "${NS}/plugins/demo-score/versions/v1" --data \
  '{"category":"l2","carrier":"grpc","implementationId":"example/l2-score-grpc/1","stages":["Score"]}')"
PICK_PLUGIN="$(admin PUT "${NS}/plugins/demo-pick/versions/v1" --data \
  '{"category":"l2","carrier":"grpc","implementationId":"example/l2-pick-grpc/1","stages":["Pick"]}')"
POOL="$(admin PUT "${NS}/pools/mock-pool" --data @- <<JSON
{
  "kind": "self_hosted",
  "protocol": {"active": "openai-chat@builtin"},
  "upstreamModel": "mock-local",
  "upstreamAuth": "none",
  "capabilities": {"operation": "openai.chat", "streaming": "true"},
  "staticEndpoints": [
    {"id": "first", "generation": "1", "address": "http://${FIRST_ADDR}", "selectable": true},
    {"id": "preferred", "generation": "1", "address": "http://${PREFERRED_ADDR}", "selectable": true}
  ],
  "l2Pipeline": {
    "score": [{"active": "demo-score@v1", "config": {"preferredId": "preferred"}}],
    "pick": [{"active": "demo-pick@v1", "config": {"mode": "single", "fallbackId": "first"}}]
  }
}
JSON
)"
ENTRY="$(admin PUT "${NS}/entries/chat" --data \
  '{"releaseGroup":"pick-demo","listener":"data","host":"chat.example.test","pathPrefix":"/","matchMode":"by_model","protocol":{"active":"openai-chat@builtin"},"primaryAuth":{"active":"api-key@builtin","config":{"keys":{"pick-demo-fake-key":"demo-caller"}}}}')"
ROUTE="$(admin PUT "${NS}/entries/chat/routes/mock-gpt" --data \
  '{"model":"mock-gpt","operationId":"openai.chat","targets":[{"pool":"mock-pool","weight":100}]}')"

SELECTIONS="[
  {\"namespace\":\"default\",\"kind\":\"PluginVersion\",\"name\":\"demo-score@v1\",\"revision\":\"$(json_field meta.revision <<<"${SCORE_PLUGIN}")\"},
  {\"namespace\":\"default\",\"kind\":\"PluginVersion\",\"name\":\"demo-pick@v1\",\"revision\":\"$(json_field meta.revision <<<"${PICK_PLUGIN}")\"},
  {\"namespace\":\"default\",\"kind\":\"BackendPool\",\"name\":\"mock-pool\",\"revision\":\"$(json_field meta.revision <<<"${POOL}")\"},
  {\"namespace\":\"default\",\"kind\":\"Entry\",\"name\":\"chat\",\"revision\":\"$(json_field meta.revision <<<"${ENTRY}")\"},
  {\"namespace\":\"default\",\"kind\":\"ModelRoute\",\"name\":\"mock-gpt\",\"revision\":\"$(json_field meta.revision <<<"${ROUTE}")\"}
]"
PREVIEW="$(admin POST /admin/v1/releases/preview --data \
  "{\"requestId\":\"pick-demo-1\",\"releaseGroup\":\"pick-demo\",\"selections\":${SELECTIONS}}")"
PREVIEW_REVISION="$(json_field plan.revision <<<"${PREVIEW}")"
printf 'Preview: %s\n' "${PREVIEW_REVISION}"
RELEASE="$(admin POST /admin/v1/releases --data \
  "{\"previewRef\":\"$(json_field previewRef <<<"${PREVIEW}")\",\"requestId\":\"pick-demo-1\",\"releaseGroup\":\"pick-demo\",\"selections\":${SELECTIONS}}")"
REVISION="$(json_field candidateRevision <<<"${RELEASE}")"
RELEASE_ID="$(json_field id <<<"${RELEASE}")"
printf 'Release submitted: %s (%s)\n' "${RELEASE_ID}" "${REVISION}"
if [[ "${REVISION}" != "${PREVIEW_REVISION}" ]]; then
  printf 'Published revision %s does not match preview %s\n' "${REVISION}" "${PREVIEW_REVISION}" >&2
  exit 1
fi
if ! wait_until "release ${REVISION} admission" admitted "${REVISION}"; then
  admin GET "/admin/v1/releases/${RELEASE_ID}" >&2 || true
  exit 1
fi

PREFERRED_INSTANCE="$(local_http "http://${PREFERRED_ADDR}/healthz" | json_field instanceId)"
CHAT="$(local_http --header 'Host: chat.example.test' \
  --header 'Authorization: Bearer pick-demo-fake-key' --header 'Content-Type: application/json' \
  --data '{"model":"mock-gpt","messages":[{"role":"user","content":"hello from the L2.Pick demo"}]}' \
  "http://${DATA_ADDR}/v1/chat/completions")"
COMPLETION_ID="$(json_field id <<<"${CHAT}")"
printf '%s\n' "${CHAT}"
if [[ "${COMPLETION_ID}" != "${PREFERRED_INSTANCE}-1" ]]; then
  printf 'Expected the first completion from preferred (%s-1), got %s\n' \
    "${PREFERRED_INSTANCE}" "${COMPLETION_ID}" >&2
  exit 1
fi
printf 'Selected endpoint via demo-score@v1 -> demo-pick@v1: preferred (mock instance %s)\n' "${PREFERRED_INSTANCE}"
