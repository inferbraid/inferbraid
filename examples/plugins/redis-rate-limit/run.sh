#!/usr/bin/env bash
# Delivery demo for the external RequestAdmit stage. Requires Linux (the host
# verifies UDS peer identity with SO_PEERCRED) and a short TMPDIR path.
#
# Demonstrates: install v1 -> publish -> hold an SSE stream -> reject a second
# concurrent request -> cancel -> upgrade to v2 -> new request -> roll back to
# a new revision based on v1. The gateway binary is built once and never
# recompiled when the plugin version changes.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
WORK="$(dirname "$(mktemp -d /tmp/inferbraid-rrl.XXXXXX)")/rrl"
mkdir -p "${WORK}"
PIDS=()
cleanup() {
  if ((${#PIDS[@]})); then
    kill "${PIDS[@]}" 2>/dev/null || true
    wait "${PIDS[@]}" 2>/dev/null || true
  fi
  if [[ -s "${WORK}/core.log" ]]; then cat "${WORK}/core.log" >&2; fi
  rm -rf -- "${WORK}"
}
trap cleanup EXIT

http() { curl --noproxy '*' --silent --show-error "$@"; }
wait_until() {
  local deadline=$((SECONDS + 15))
  while ((SECONDS < deadline)); do "$@" >/dev/null 2>&1 && return; sleep 0.05; done
  echo "timeout waiting: $*" >&2; return 1
}
json_field() {
  python3 -c 'import json,sys
v=json.load(sys.stdin)
for k in sys.argv[1].split("."): v=v[k]
print(v)' "$1"
}
admin() {
  http --request "$1" --header "Authorization: Bearer test-token" \
    --header 'Content-Type: application/json' "${@:3}" "${ADMIN_URL}$2"
}

echo "== build (gateway once, plugin v1 and v2 as separate versions) =="
(cd "${ROOT}" && go build -mod=readonly -o "${WORK}/" ./cmd/inferbraid ./cmd/mockopenai)
(cd "${ROOT}/examples/plugins/redis-rate-limit" && go build -o "${WORK}/rate-limit-v1" .)
cp "${WORK}/rate-limit-v1" "${WORK}/rate-limit-v2"

read -r DATA_ADDR ADMIN_ADDR UP_ADDR <<<"$(python3 - <<'PY'
import contextlib, socket
with contextlib.ExitStack() as s:
  out=[]
  for _ in range(3):
    l=s.enter_context(socket.socket()); l.bind(("127.0.0.1",0)); out.append("127.0.0.1:%d"%l.getsockname()[1])
  print(*out)
PY
)"
ADMIN_URL="http://${ADMIN_ADDR}"
SOCK_V1="${WORK}/rrl-v1.sock"
SOCK_V2="${WORK}/rrl-v2.sock"

cat >"${WORK}/plugins.json" <<JSON
[
  {"name":"rrl","version":"v1","implementationId":"example/rrl/v1","category":"l1","stages":["RequestAdmit"],"socket":"${SOCK_V1}"},
  {"name":"rrl","version":"v2","implementationId":"example/rrl/v2","category":"l1","stages":["RequestAdmit"],"socket":"${SOCK_V2}"}
]
JSON

echo "== start upstream, plugins, gateway =="
"${WORK}/mockopenai" --listen "${UP_ADDR}" >"${WORK}/up.log" 2>&1 & PIDS+=("$!")
"${WORK}/rate-limit-v1" --socket "${SOCK_V1}" --version rrl@v1 --max-rpm 100 --max-concurrent 1 >"${WORK}/rrl-v1.log" 2>&1 & PIDS+=("$!")
"${WORK}/rate-limit-v2" --socket "${SOCK_V2}" --version rrl@v2 --max-rpm 100 --max-concurrent 4 >"${WORK}/rrl-v2.log" 2>&1 & PIDS+=("$!")
"${WORK}/inferbraid" serve --store "sqlite://${WORK}/ib.db" \
  --listen "${DATA_ADDR}" --admin-listen "${ADMIN_ADDR}" --admin-token test-token \
  --release-group rrl-demo --allow-loopback --disable-dashboard \
  --plugin-catalog-file "${WORK}/plugins.json" >"${WORK}/core.log" 2>&1 & PIDS+=("$!")

wait_until "plugin v1" test -S "${SOCK_V1}"
wait_until "plugin v2" test -S "${SOCK_V2}"
wait_until "admin" http --fail "${ADMIN_URL}/healthz"
wait_until "data plane" http --fail "http://${DATA_ADDR}/healthz"

NS="/admin/v1/namespaces/default"
P1="$(admin PUT "${NS}/plugins/rrl/versions/v1" --data '{"category":"l1","carrier":"grpc","implementationId":"example/rrl/v1","stages":["RequestAdmit"]}' | json_field meta.revision)"
ENTRY="$(admin PUT "${NS}/entries/chat" --data '{"releaseGroup":"rrl-demo","listener":"data","host":"chat.example.test","pathPrefix":"/","matchMode":"by_model","protocol":{"active":"openai-chat@builtin"},"primaryAuth":{"active":"api-key@builtin","config":{"keys":{"demo-key":"demo-user"}}}}' | json_field meta.revision)"
POOL="$(admin PUT "${NS}/pools/mock" --data "{\"kind\":\"self_hosted\",\"protocol\":{\"active\":\"openai-chat@builtin\"},\"upstreamModel\":\"mock\",\"upstreamAuth\":\"none\",\"capabilities\":{\"operation\":\"openai.chat\",\"streaming\":\"true\"},\"staticEndpoints\":[{\"id\":\"a\",\"generation\":\"1\",\"address\":\"http://${UP_ADDR}\",\"selectable\":true}]}" | json_field meta.revision)"
ROUTE_V1="$(admin PUT "${NS}/entries/chat/routes/mock-gpt" --data '{"model":"mock-gpt","operationId":"openai.chat","targets":[{"pool":"mock","weight":100}],"requestAdmitPipeline":[{"active":"rrl@v1"}]}' | json_field meta.revision)"

selections() {
  cat <<JSON
[{"namespace":"default","kind":"PluginVersion","name":"rrl@v1","revision":"${P1}"},
 {"namespace":"default","kind":"Entry","name":"chat","revision":"${ENTRY}"},
 {"namespace":"default","kind":"BackendPool","name":"mock","revision":"${POOL}"},
 {"namespace":"default","kind":"ModelRoute","name":"mock-gpt","revision":"$1"}]
JSON
}
publish() {
  local id="$1" base="$2" route_rev="$3"
  admin POST /admin/v1/releases --data "{\"requestId\":\"${id}\",\"releaseGroup\":\"rrl-demo\",\"baseRevision\":\"${base}\",\"selections\":$(selections "${route_rev}")}"
}
admitted() {
  http "${ADMIN_URL}/admin/v1/status" | python3 -c 'import json,sys
s=json.load(sys.stdin); print(s["committedRevision"]==s["appliedRevision"]==sys.argv[1] and s["admitted"])' "$1" | grep -q True
}

echo "== publish v1 =="
PREVIEW="$(admin POST /admin/v1/releases/preview --data "{\"releaseGroup\":\"rrl-demo\",\"selections\":$(selections "${ROUTE_V1}")}")"
REV1="$(publish rrl-1 "" "${ROUTE_V1}" | json_field candidateRevision)"
wait_until "v1 admission" admitted "${REV1}"
echo "v1 revision: ${REV1}"

chat() {
  # $1 = "stream" or "json"; writes response headers status to stdout.
  local body='{"model":"mock-gpt","messages":[{"role":"user","content":"demo"}],"stream":'"$2"'}'
  http --max-time "${3:-3}" --write-out '\n%{http_code}' \
    --header 'Host: chat.example.test' --header 'Authorization: Bearer demo-key' \
    --header 'Content-Type: application/json' --data "${body}" \
    "http://${DATA_ADDR}/v1/chat/completions"
}

echo "== hold an SSE stream, then reject a concurrent request (429, zero upstream) =="
chat stream true 2 >"${WORK}/stream1.out" & STREAM_PID=$!
sleep 0.4
STATUS2="$(chat stream true 2 | tail -1)"
echo "concurrent status: ${STATUS2}"
if [[ "${STATUS2}" != "429" ]]; then
  echo "expected 429 for concurrent request, got ${STATUS2}" >&2; exit 1
fi
kill "${STREAM_PID}" 2>/dev/null || true; wait "${STREAM_PID}" 2>/dev/null || true
echo "cancelled first stream"

echo "== upgrade to v2 (concurrency 4) without recompiling the gateway =="
P2="$(admin PUT "${NS}/plugins/rrl/versions/v2" --data '{"category":"l1","carrier":"grpc","implementationId":"example/rrl/v2","stages":["RequestAdmit"]}' | json_field meta.revision)"
# Build a selections variant pointing at v2 for the upgrade release.
ROUTE_V2="$(admin PUT "${NS}/entries/chat/routes/mock-gpt" --data '{"model":"mock-gpt","operationId":"openai.chat","targets":[{"pool":"mock","weight":100}],"requestAdmitPipeline":[{"active":"rrl@v2"}]}' | json_field meta.revision)"
UPGRADE_SELECTIONS="[{\"namespace\":\"default\",\"kind\":\"PluginVersion\",\"name\":\"rrl@v2\",\"revision\":\"${P2}\"},{\"namespace\":\"default\",\"kind\":\"Entry\",\"name\":\"chat\",\"revision\":\"${ENTRY}\"},{\"namespace\":\"default\",\"kind\":\"BackendPool\",\"name\":\"mock\",\"revision\":\"${POOL}\"},{\"namespace\":\"default\",\"kind\":\"ModelRoute\",\"name\":\"mock-gpt\",\"revision\":\"${ROUTE_V2}\"}]"
REV2="$(admin POST /admin/v1/releases --data "{\"requestId\":\"rrl-2\",\"releaseGroup\":\"rrl-demo\",\"baseRevision\":\"${REV1}\",\"selections\":${UPGRADE_SELECTIONS}}" | json_field candidateRevision)"
wait_until "v2 admission" admitted "${REV2}"
echo "v2 revision: ${REV2}"
STATUS3="$(chat json false 2 | tail -1)"
echo "post-upgrade status: ${STATUS3}"
[[ "${STATUS3}" == "200" ]] || { echo "v2 request failed: ${STATUS3}" >&2; exit 1; }

echo "== roll back to a new revision based on v1 =="
RB_SELECTIONS="$(selections "${ROUTE_V1}")"
REV_RB="$(admin POST /admin/v1/releases --data "{\"requestId\":\"rrl-rollback\",\"releaseGroup\":\"rrl-demo\",\"baseRevision\":\"${REV2}\",\"selections\":${RB_SELECTIONS}}" | json_field candidateRevision)"
wait_until "rollback admission" admitted "${REV_RB}"
echo "rollback revision: ${REV_RB}"
STATUS4="$(chat json false 2 | tail -1)"
echo "post-rollback status: ${STATUS4}"
[[ "${STATUS4}" == "200" ]] || { echo "rollback request failed: ${STATUS4}" >&2; exit 1; }

echo "PASS: install -> publish -> long stream + reject -> upgrade -> rollback, gateway never recompiled"
