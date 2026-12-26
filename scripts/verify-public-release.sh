#!/usr/bin/env bash
# Clean-environment drill using release artifacts and a local mock. Set
# INFERBRAID_PUBLIC_DRILL_ARTIFACT_DIR to smoke-test a local package offline.
set -euo pipefail

version="${VERSION:-}"
repository="${GITHUB_REPOSITORY:-inferbraid/inferbraid}"
digest="${IMAGE_DIGEST:-}"
artifact_dir="${INFERBRAID_PUBLIC_DRILL_ARTIFACT_DIR:-}"
workdir="${INFERBRAID_PUBLIC_DRILL_DIR:-$(mktemp -d)}"

if [[ -z "$version" || ! "$version" =~ ^[A-Za-z0-9._-]+$ ]]; then
  echo "ERROR: VERSION must be a valid artifact tag" >&2
  exit 1
fi
if [[ -n "$artifact_dir" ]]; then
  artifact_dir="$(cd -- "$artifact_dir" && pwd -P)"
else
  if [[ ! "$digest" =~ ^sha256:[0-9a-f]{64}$ ]]; then
    echo "ERROR: IMAGE_DIGEST must be sha256:<64 hex characters> in public mode" >&2
    exit 1
  fi
  if ! command -v docker >/dev/null 2>&1; then
    echo "ERROR: Docker is required to verify the public image" >&2
    exit 1
  fi
fi

binary="inferbraid-${version}-linux-amd64"
mkdir -p "$workdir"
workdir="$(cd -- "$workdir" && pwd -P)"
cd "$workdir"
echo "Verifying Core ${version} in ${workdir}"

if [[ -n "$artifact_dir" ]]; then
  cp -- "${artifact_dir}/${binary}" "${artifact_dir}/${binary}.sha256" .
else
  base="https://github.com/${repository}/releases/download/${version}"
  for asset in "$binary" "${binary}.sha256"; do
    curl -q --fail --silent --show-error --location --output "$asset" "${base}/${asset}"
  done
fi
sha256sum -c "${binary}.sha256"
chmod 0755 "$binary"

actual="$("./$binary" version)"
if [[ "$actual" != "$version" ]]; then
  echo "ERROR: binary version=$actual, want $version" >&2
  exit 1
fi

if [[ -z "$artifact_dir" ]]; then
  docker_config="$(mktemp -d "${workdir}/anonymous-docker.XXXXXX")"
  docker --config "$docker_config" pull "ghcr.io/${repository}/core@${digest}"
fi

cat >mock.py <<'PY'
import json
import re
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer

MAX_BODY = 1 << 20

class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    timeout = 5

    def log_message(self, *_args):
        return

    def respond(self, content_type, *parts):
        self.send_response(200)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(sum(len(part) for part in parts)))
        self.end_headers()
        for part in parts:
            self.wfile.write(part)
            self.wfile.flush()

    def do_GET(self):
        if self.path == "/healthz":
            self.respond("application/json", b'{"instanceId":"public-drill-mock"}')
            return
        self.send_error(404)

    def exact_bytes(self, length):
        data = self.rfile.read(length)
        if len(data) != length:
            raise ValueError("truncated request body")
        return data

    def request_body(self):
        encoding = self.headers.get("Transfer-Encoding", "").strip().lower()
        if not encoding:
            length = self.headers.get("Content-Length", "")
            if not re.fullmatch(r"[0-9]{1,7}", length) or int(length) > MAX_BODY:
                raise ValueError("missing or oversized Content-Length")
            return self.exact_bytes(int(length))
        if encoding != "chunked" or "Content-Length" in self.headers:
            raise ValueError("unsupported request framing")
        body = bytearray()
        for _ in range(2048):
            line = self.rfile.readline(128)
            if not line.endswith(b"\r\n") or not re.fullmatch(rb"[0-9a-fA-F]{1,8}", line[:-2]):
                raise ValueError("invalid chunk header")
            length = int(line[:-2], 16)
            if length == 0:
                if self.exact_bytes(2) != b"\r\n":
                    raise ValueError("unexpected chunked trailer")
                return body
            if len(body) + length > MAX_BODY:
                raise ValueError("oversized chunked request body")
            body.extend(self.exact_bytes(length))
            if self.exact_bytes(2) != b"\r\n":
                raise ValueError("invalid chunk terminator")
        raise ValueError("too many chunks")

    def do_POST(self):
        if self.path != "/v1/chat/completions":
            self.send_error(404)
            return
        try:
            payload = json.loads(self.request_body())
            if not isinstance(payload, dict) or type(payload.get("stream")) is not bool:
                raise ValueError("stream must be explicitly true or false")
        except (ValueError, OSError):
            self.send_error(400, "Invalid mock request body")
            return
        if payload["stream"]:
            self.respond("text/event-stream",
                b'data: {"choices":[{"index":0,"delta":{"content":"public-drill-sse"}}]}\n\n',
                b"data: [DONE]\n\n")
        else:
            self.respond("application/json",
                b'{"choices":[{"index":0,"message":{"role":"assistant","content":"public-drill-json"}}]}')

HTTPServer(("127.0.0.1", int(sys.argv[1])), Handler).serve_forever()
PY

cleanup() {
  if [[ -n "${gateway_pid:-}" ]]; then kill "$gateway_pid" 2>/dev/null || true; fi
  if [[ -n "${mock_pid:-}" ]]; then kill "$mock_pid" 2>/dev/null || true; fi
  wait "${gateway_pid:-}" 2>/dev/null || true
  wait "${mock_pid:-}" 2>/dev/null || true
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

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
  --production \
  --store "sqlite://${workdir}/public.db" \
  --listen "127.0.0.1:$(<data.port)" \
  --admin-listen "127.0.0.1:$(<admin.port)" \
  --release-group public-drill \
  --admin-token-file "${workdir}/admin.token" \
  --allow-loopback >gateway.log 2>&1 &
gateway_pid=$!

local_request() {
  curl -q --noproxy '*' --max-time 10 --fail --silent --show-error "$@"
}

for _ in $(seq 1 200); do
  if local_request "${admin_url}/healthz" >/dev/null 2>&1 &&
     local_request "${mock_addr}/healthz" >/dev/null 2>&1; then break; fi
  sleep 0.05
done
local_request "${mock_addr}/healthz" >/dev/null
local_request "${admin_url}/" >dashboard.html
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
  echo "ERROR: Core artifact did not serve a Dashboard module" >&2
  exit 1
fi
local_request "${admin_url}${dashboard_asset}" >dashboard.js
test -s dashboard.js

admin_request() {
  local_request \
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
  '{"releaseGroup":"public-drill","authMode":"public","listener":"data","host":"chat.example.test","pathPrefix":"/","matchMode":"by_model","protocol":{"active":"openai-chat@builtin"},"primaryAuth":{"active":"api-key@builtin","config":{"keys":{"public-drill-fake-key":"public-user"}}}}')"
route="$(admin_request PUT "${admin_url}/admin/v1/namespaces/default/entries/chat/routes/mock-gpt" \
  '{"model":"mock-gpt","operationId":"openai.chat","targets":[{"pool":"local-mock","weight":100}]}')"
pool="$(admin_request PUT "${admin_url}/admin/v1/namespaces/default/pools/local-mock" \
  "{\"kind\":\"self_hosted\",\"protocol\":{\"active\":\"openai-chat@builtin\"},\"upstreamModel\":\"mock-gpt\",\"upstreamAuth\":\"none\",\"capabilities\":{\"operation\":\"openai.chat\",\"streaming\":\"true\"},\"staticEndpoints\":[{\"id\":\"mock-1\",\"generation\":\"1\",\"address\":\"${mock_addr}\",\"selectable\":true}]}")"
selections="[{\"namespace\":\"default\",\"kind\":\"Entry\",\"name\":\"chat\",\"revision\":\"$(json_field meta.revision <<<"$entry")\"},{\"namespace\":\"default\",\"kind\":\"ModelRoute\",\"name\":\"mock-gpt\",\"revision\":\"$(json_field meta.revision <<<"$route")\"},{\"namespace\":\"default\",\"kind\":\"BackendPool\",\"name\":\"local-mock\",\"revision\":\"$(json_field meta.revision <<<"$pool")\"}]"

admin_request POST "${admin_url}/admin/v1/releases/preview" \
  "{\"requestId\":\"public-drill-release\",\"releaseGroup\":\"public-drill\",\"selections\":${selections}}" >preview.json
release="$(admin_request POST "${admin_url}/admin/v1/releases" \
  "{\"previewRef\":\"$(json_field previewRef <preview.json)\",\"requestId\":\"public-drill-release\",\"releaseGroup\":\"public-drill\",\"selections\":${selections}}")"
revision="$(json_field candidateRevision <<<"$release")"

for _ in $(seq 1 200); do
  status="$(admin_request GET "${admin_url}/admin/v1/status" '')"
  if [[ "$(json_field appliedRevision <<<"$status")" == "$revision" ]] &&
     [[ "$(json_field admitted <<<"$status")" == "True" ]]; then break; fi
  sleep 0.05
done
if [[ "$(json_field appliedRevision <<<"$status")" != "$revision" ]] ||
   [[ "$(json_field admitted <<<"$status")" != "True" ]]; then
  echo "ERROR: release ${revision} was not applied and admitted" >&2
  exit 1
fi

for stream in false true; do
  content_type="$(local_request \
    --header "Host: chat.example.test" \
    --header "Authorization: Bearer public-drill-fake-key" \
    --header "Content-Type: application/json" \
    --data "{\"model\":\"mock-gpt\",\"stream\":${stream},\"messages\":[{\"role\":\"user\",\"content\":\"hello\"}]}" \
    --output "chat-${stream}.out" --write-out '%{content_type}' "${data_url}/v1/chat/completions")"
  expected="application/json"
  if [[ "$stream" == "true" ]]; then expected="text/event-stream"; fi
  if [[ "${content_type%%;*}" != "$expected" ]]; then
    echo "ERROR: stream=${stream} Content-Type=${content_type}, want ${expected}" >&2
    exit 1
  fi
done

python3 - <<'PY'
import json
from pathlib import Path

reply = json.loads(Path("chat-false.out").read_text(encoding="utf-8"))
if reply["choices"][0]["message"]["content"] != "public-drill-json":
    raise SystemExit("ERROR: unexpected JSON completion content")

events = [line[5:].strip() for line in Path("chat-true.out").read_text(encoding="utf-8").splitlines()
          if line.startswith("data:")]
if not events or events[-1] != "[DONE]" or events.count("[DONE]") != 1:
    raise SystemExit("ERROR: expected SSE completion marker after streamed data")
choices = [choice for event in events[:-1] for choice in json.loads(event)["choices"]]
if not any(choice["delta"].get("content") == "public-drill-sse" for choice in choices):
    raise SystemExit("ERROR: expected mock content in an SSE data event")
PY

if [[ -n "$artifact_dir" ]]; then
  echo "LOCAL ARTIFACT DRILL OK version=${version} workdir=${workdir}"
else
  echo "PUBLIC DRILL OK version=${version} workdir=${workdir}"
fi
echo "This local drill uses a mock upstream and is not production evidence."
