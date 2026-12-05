#!/usr/bin/env bash
# Local single-node smoke: mock OpenAI + inferbraid reverse proxy.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

DATA_LISTEN="${DATA_LISTEN:-:18080}"
ADMIN_LISTEN="${ADMIN_LISTEN:-:19090}"
MOCK_LISTEN="${MOCK_LISTEN:-:18081}"
STORE_DSN="${STORE_DSN:-sqlite:///tmp/inferbraid-smoke.db}"

mkdir -p bin
go build -o bin/mockopenai ./cmd/mockopenai
go build -o bin/inferbraid ./cmd/inferbraid

cleanup() {
  [[ -n "${MOCK_PID:-}" ]] && kill "$MOCK_PID" 2>/dev/null || true
  [[ -n "${GW_PID:-}" ]] && kill "$GW_PID" 2>/dev/null || true
}
trap cleanup EXIT

./bin/mockopenai --listen "127.0.0.1${MOCK_LISTEN}" &
MOCK_PID=$!
./bin/inferbraid serve \
  --store "$STORE_DSN" \
  --listen "127.0.0.1${DATA_LISTEN}" \
  --admin-listen "127.0.0.1${ADMIN_LISTEN}" \
  --upstream "http://127.0.0.1${MOCK_LISTEN}" &
GW_PID=$!

sleep 0.8

echo "== healthz =="
curl -sf "http://127.0.0.1${ADMIN_LISTEN}/healthz"; echo
curl -sf "http://127.0.0.1${DATA_LISTEN}/healthz"; echo
echo "== admin plugins =="
curl -sf "http://127.0.0.1${ADMIN_LISTEN}/admin/v1/plugins"; echo
echo "== chat via gateway =="
curl -sf "http://127.0.0.1${DATA_LISTEN}/v1/chat/completions" \
  -H 'Content-Type: application/json' \
  -d '{"model":"mock-gpt","messages":[{"role":"user","content":"hello inferbraid"}]}'
echo
echo "smoke ok"
