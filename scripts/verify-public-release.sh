#!/usr/bin/env bash
# Clean-environment drill using only published artifacts plus a local mock.
set -euo pipefail

version="${VERSION:-}"
repository="${GITHUB_REPOSITORY:-inferbraid/inferbraid}"
digest="${IMAGE_DIGEST:-}"
workdir="${INFERBRAID_PUBLIC_DRILL_DIR:-$(mktemp -d)}"

if [[ -z "$version" || ! "$version" =~ ^[A-Za-z0-9._-]+$ ]]; then
  echo "ERROR: VERSION must be a released tag" >&2
  exit 1
fi
if [[ -z "$digest" || ! "$digest" =~ ^sha256:[0-9a-f]{64}$ ]]; then
  echo "ERROR: IMAGE_DIGEST must be sha256:<64 hex characters>" >&2
  exit 1
fi

base="https://github.com/${repository}/releases/download/${version}"
binary="inferbraid-${version}-linux-amd64"
mkdir -p "$workdir"
cd "$workdir"

curl --fail --silent --show-error --location --output "$binary" \
  "${base}/${binary}"
curl --fail --silent --show-error --location --output "${binary}.sha256" \
  "${base}/${binary}.sha256"
sha256sum -c "${binary}.sha256"
chmod 0755 "$binary"

actual="$("./$binary" version)"
if [[ "$actual" != "$version" ]]; then
  echo "ERROR: downloaded binary version=$actual, want $version" >&2
  exit 1
fi

if command -v docker >/dev/null 2>&1; then
  docker pull "ghcr.io/${repository}/core@${digest}"
else
  echo "NOTE: docker not available; image pull step was not executed" >&2
fi

cat >mock.py <<'PY'
import json
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer

class Handler(BaseHTTPRequestHandler):
    def log_message(self, *_args):
        return

    def do_GET(self):
        if self.path == "/healthz":
            body = json.dumps({"instanceId": "public-drill-mock"}).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        self.send_response(404)
        self.end_headers()

    def do_POST(self):
        length = int(self.headers.get("Content-Length", "0"))
        payload = json.loads(self.rfile.read(length) or b"{}")
        if payload.get("stream"):
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.end_headers()
            self.wfile.write(b'data: {"choices":[{"delta":{"content":"ok"}}]}\n\n')
            self.wfile.write(b"data: [DONE]\n\n")
            return
        body = json.dumps({"model": "public-drill-mock", "choices": []}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

HTTPServer(("127.0.0.1", int(sys.argv[1])), Handler).serve_forever()
PY

cleanup() {
  if [[ -n "${gateway_pid:-}" ]]; then kill "$gateway_pid" 2>/dev/null || true; fi
  if [[ -n "${mock_pid:-}" ]]; then kill "$mock_pid" 2>/dev/null || true; fi
  wait "${gateway_pid:-}" 2>/dev/null || true
  wait "${mock_pid:-}" 2>/dev/null || true
}
trap cleanup EXIT INT TERM

python3 -c '
import socket, sys
s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()
' >mock.port
mock_port="$(<mock.port)"
mock_addr="http://127.0.0.1:${mock_port}"
python3 mock.py "${mock_port}" >mock.log 2>&1 &
mock_pid=$!

python3 -c '
import socket
s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()
' >data.port
python3 -c '
import socket
s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()
' >admin.port
data_url="http://127.0.0.1:$(<data.port)"
admin_url="http://127.0.0.1:$(<admin.port)"
token="public-drill-fake-token"
printf '%s\n' "$token" >admin.token
chmod 0600 admin.token

./"$binary" serve \
  --mode=merged \
  --store "sqlite://${workdir}/public.db" \
  --listen "127.0.0.1:$(<data.port)" \
  --admin-listen "127.0.0.1:$(<admin.port)" \
  --release-group public-drill \
  --admin-token-file "${workdir}/admin.token" \
  --allow-loopback >gateway.log 2>&1 &
gateway_pid=$!

for _ in $(seq 1 200); do
  if curl --fail --silent "${admin_url}/healthz" >/dev/null &&
     curl --fail --silent "${mock_addr}/healthz" >/dev/null; then break; fi
  sleep 0.05
done
curl --fail --silent --show-error "${mock_addr}/healthz" >/dev/null
curl --fail --silent --show-error "${admin_url}/" >dashboard.html
dashboard_asset="$(python3 - <<'PY'
from html.parser import HTMLParser

class Assets(HTMLParser):
    def handle_starttag(self, tag, attrs):
        fields = dict(attrs)
        src = fields.get("src", "")
        if tag == "script" and fields.get("type") == "module" and src.startswith("/assets/"):
            print(src)

parser = Assets()
with open("dashboard.html", encoding="utf-8") as html:
    parser.feed(html.read())
PY
)"
if [[ -z "$dashboard_asset" ]]; then
  echo "ERROR: downloaded Core artifact did not serve a Dashboard module" >&2
  exit 1
fi
curl --fail --silent --show-error "${admin_url}${dashboard_asset}" >dashboard.js
test -s dashboard.js

admin_request() {
  curl --fail --silent --show-error \
    --request "$1" \
    --header "Authorization: Bearer ${token}" \
    --header "Content-Type: application/json" \
    --data "$3" "$2"
}
json_field() {
  python3 -c '
import json, sys
value = json.load(sys.stdin)
for part in sys.argv[1].split("."):
    value = value[part]
print(value)
' "$1"
}

entry="$(admin_request PUT "${admin_url}/admin/v1/namespaces/default/entries/chat" \
  '{"releaseGroup":"public-drill","listener":"data","host":"chat.example.test","pathPrefix":"/","matchMode":"by_model","protocol":{"active":"openai-chat@builtin"},"primaryAuth":{"active":"api-key@builtin","config":{"keys":{"public-drill-fake-key":"public-user"}}}}')"
route="$(admin_request PUT "${admin_url}/admin/v1/namespaces/default/entries/chat/routes/mock-gpt" \
  '{"model":"mock-gpt","operationId":"openai.chat","targets":[{"pool":"local-mock","weight":100}]}')"
pool="$(admin_request PUT "${admin_url}/admin/v1/namespaces/default/pools/local-mock" \
  "{\"kind\":\"self_hosted\",\"protocol\":{\"active\":\"openai-chat@builtin\"},\"upstreamModel\":\"mock-gpt\",\"upstreamAuth\":\"none\",\"capabilities\":{\"operation\":\"openai.chat\",\"streaming\":\"true\"},\"staticEndpoints\":[{\"id\":\"mock-1\",\"generation\":\"1\",\"address\":\"${mock_addr}\",\"selectable\":true}]}")"
selections="[{\"namespace\":\"default\",\"kind\":\"Entry\",\"name\":\"chat\",\"revision\":\"$(json_field meta.revision <<<"$entry")\"},{\"namespace\":\"default\",\"kind\":\"ModelRoute\",\"name\":\"mock-gpt\",\"revision\":\"$(json_field meta.revision <<<"$route")\"},{\"namespace\":\"default\",\"kind\":\"BackendPool\",\"name\":\"local-mock\",\"revision\":\"$(json_field meta.revision <<<"$pool")\"}]"

admin_request POST "${admin_url}/admin/v1/releases/preview" \
  "{\"releaseGroup\":\"public-drill\",\"selections\":${selections}}" >preview.json
release="$(admin_request POST "${admin_url}/admin/v1/releases" \
  "{\"requestId\":\"public-drill-release\",\"releaseGroup\":\"public-drill\",\"selections\":${selections}}")"
revision="$(json_field candidateRevision <<<"$release")"

for _ in $(seq 1 200); do
  status="$(admin_request GET "${admin_url}/admin/v1/status" '')"
  if [[ "$(json_field appliedRevision <<<"$status")" == "$revision" ]] &&
     [[ "$(json_field admitted <<<"$status")" == "True" ]]; then break; fi
  sleep 0.05
done

for stream in false true; do
  curl --fail --silent --show-error \
    --header "Host: chat.example.test" \
    --header "Authorization: Bearer public-drill-fake-key" \
    --header "Content-Type: application/json" \
    --data "{\"model\":\"mock-gpt\",\"stream\":${stream},\"messages\":[{\"role\":\"user\",\"content\":\"hello\"}]}" \
    "${data_url}/v1/chat/completions" >"chat-${stream}.out"
done

echo "PUBLIC DRILL OK version=${version} workdir=${workdir}"
echo "This local drill uses a mock upstream and is not production evidence."
