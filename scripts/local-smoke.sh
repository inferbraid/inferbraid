#!/usr/bin/env bash
# Local single-node smoke: mock OpenAI + inferbraid reverse proxy.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

DATA_LISTEN="${DATA_LISTEN:-:18080}"
ADMIN_LISTEN="${ADMIN_LISTEN:-:19090}"
MOCK_LISTEN="${MOCK_LISTEN:-:18081}"
WORK_DIR="$(mktemp -d)"
STORE_DSN="${STORE_DSN:-sqlite://${WORK_DIR}/smoke.db}"

cleanup() {
  [[ -n "${MOCK_PID:-}" ]] && kill "$MOCK_PID" 2>/dev/null || true
  [[ -n "${GW_PID:-}" ]] && kill "$GW_PID" 2>/dev/null || true
  wait
  rm -rf -- "$WORK_DIR"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

go build -o "${WORK_DIR}/mockopenai" ./cmd/mockopenai
go build -o "${WORK_DIR}/inferbraid" ./cmd/inferbraid

"${WORK_DIR}/mockopenai" --listen "127.0.0.1${MOCK_LISTEN}" &
MOCK_PID=$!
"${WORK_DIR}/inferbraid" serve \
  --store "$STORE_DSN" \
  --listen "127.0.0.1${DATA_LISTEN}" \
  --admin-listen "127.0.0.1${ADMIN_LISTEN}" \
  --allow-loopback \
  --upstream "http://127.0.0.1${MOCK_LISTEN}" &
GW_PID=$!

local_request() {
  curl -q --noproxy '*' --max-time 10 --fail --silent --show-error "$@"
}

for ((attempt = 0; attempt < 100; attempt++)); do
  if ! kill -0 "$MOCK_PID" "$GW_PID" 2>/dev/null; then break; fi
  if local_request "http://127.0.0.1${MOCK_LISTEN}/healthz" >/dev/null 2>&1 &&
     local_request "http://127.0.0.1${ADMIN_LISTEN}/healthz" >/dev/null 2>&1 &&
     local_request "http://127.0.0.1${DATA_LISTEN}/healthz" >/dev/null 2>&1; then
    break
  fi
  sleep 0.1
done
if ((attempt == 100)) || ! kill -0 "$MOCK_PID" "$GW_PID" 2>/dev/null; then
  echo "ERROR: local gateway or mock did not start" >&2
  exit 1
fi

echo "== healthz =="
local_request "http://127.0.0.1${ADMIN_LISTEN}/healthz"; echo
local_request "http://127.0.0.1${DATA_LISTEN}/healthz"; echo
echo "== admin plugins =="
local_request "http://127.0.0.1${ADMIN_LISTEN}/admin/v1/plugins"; echo
echo "== chat via gateway =="
local_request "http://127.0.0.1${DATA_LISTEN}/v1/chat/completions" \
  -H 'Content-Type: application/json' \
  -d '{"model":"mock-gpt","messages":[{"role":"user","content":"hello inferbraid"}]}'
echo
echo "smoke ok"
