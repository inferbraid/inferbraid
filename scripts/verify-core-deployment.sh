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

admin_tls=()
if [[ "$admin_url" == https://* ]]; then
  admin_tls=(--cacert "${ADMIN_CA_FILE:?ADMIN_CA_FILE is required for HTTPS Admin}"
    --cert "${ADMIN_CERT_FILE:?ADMIN_CERT_FILE is required for HTTPS Admin}"
    --key "${ADMIN_KEY_FILE:?ADMIN_KEY_FILE is required for HTTPS Admin}")
fi

admin_request() {
  curl --fail --silent --show-error "${admin_tls[@]}" \
    --header "Authorization: Bearer ${token}" "${admin_url}${1}"
}

ready="$(curl --fail --silent --show-error "${admin_tls[@]}" "${admin_url}/readyz")"
if [[ "$ready" != *'"status":"ready"'* ]]; then
  echo "ERROR: control plane readiness = $ready" >&2
  exit 1
fi

data_ready="$(curl --fail --silent --show-error "${data_url}/readyz")"
if [[ "$data_ready" != *'"status":"ready"'* && "$data_ready" != *'"ready":true'* ]]; then
  echo "ERROR: data plane readiness = $data_ready" >&2
  exit 1
fi

reported="$(admin_request /admin/v1/version)"
if [[ "$reported" != *"\"version\":\"${version}\""* ]]; then
  echo "ERROR: deployed version = $reported, want $version" >&2
  exit 1
fi

status="$(admin_request /admin/v1/status)"
if [[ "$status" != *'"converged":true'* && "$status" != *'"admitted":true'* ]]; then
  echo "ERROR: release group is not converged or admitted: $status" >&2
  exit 1
fi

responses="$(mktemp -d)"
trap 'rm -rf -- "$responses"' EXIT
shopt -s nocasematch

for stream in false true; do
  response="$(curl --fail --silent --show-error \
    --header "Host: ${host}" \
    --header "Authorization: Bearer ${caller_key}" \
    --header "Content-Type: application/json" \
    --data "{\"model\":\"${model}\",\"stream\":${stream},\"messages\":[{\"role\":\"user\",\"content\":\"deployment verification\"}]}" \
    --output "${responses}/${stream}.out" --write-out '%{http_code} %{content_type}' \
    "${data_url}/v1/chat/completions")"
  http_code="${response%% *}"
  content_type="${response#* }"
  media_type="${content_type%%;*}"
  expected="application/json"
  if [[ "$stream" == "true" ]]; then expected="text/event-stream"; fi
  if [[ "$http_code" != 2[0-9][0-9] || ! "$media_type" =~ ^[[:blank:]]*${expected}[[:blank:]]*$ ]]; then
    echo "ERROR: stream=${stream} expected a 2xx ${expected} completion, got ${response}" >&2
    exit 1
  fi
done

python3 - "$responses" <<'PY'
import json
import sys
from pathlib import Path


def reject_non_json_constant(constant):
    raise ValueError(f"{constant} is not valid JSON")


def completion_choices(payload):
    if not isinstance(payload, dict) or payload.get("error") is not None:
        raise ValueError("expected a completion object without an error")
    choices = payload.get("choices")
    if not isinstance(choices, list) or not all(isinstance(choice, dict) for choice in choices):
        raise ValueError("expected an array of completion choices")
    if any(choice.get("error") is not None or choice.get("finish_reason") == "error" for choice in choices):
        raise ValueError("completion choice reports an error")
    return choices


def verify_json(body):
    choices = completion_choices(json.load(body, parse_constant=reject_non_json_constant))
    if not choices:
        raise ValueError("no completion choices")
    for choice in choices:
        message = choice.get("message")
        if not isinstance(message, dict) or message.get("role") != "assistant":
            raise ValueError("expected an assistant message")
        content = message.get("content")
        if not isinstance(content, str) or not content.strip():
            raise ValueError("expected non-empty assistant content")


def verify_sse(body):
    event_type = ""
    data = []
    seen_content = False
    done = False
    for raw_line in body:
        line = raw_line.rstrip("\n")
        if line:
            field, _, value = line.partition(":")
            if field in ("data", "event") and done:
                raise ValueError("unexpected event after [DONE]")
            if value.startswith(" "):
                value = value[1:]
            if field == "event":
                event_type = value
            elif field == "data":
                data.append(value)
            continue

        # SSE dispatches an event only when its terminating blank line arrives.
        if event_type == "error":
            raise ValueError("received an error event")
        event_type = ""
        if not data:
            continue
        payload = "\n".join(data)
        data.clear()
        if payload.strip() == "[DONE]":
            done = True
            continue
        choices = completion_choices(json.loads(payload, parse_constant=reject_non_json_constant))
        if not all(isinstance(choice.get("delta"), dict) for choice in choices):
            raise ValueError("expected a delta in every streamed choice")
        # Role and usage-only events are not evidence of a text completion.
        seen_content = seen_content or any(
            isinstance(choice["delta"].get("content"), str) and choice["delta"]["content"]
            for choice in choices
        )

    if not seen_content or not done:
        raise ValueError("expected streamed text and a complete [DONE] event")


responses = Path(sys.argv[1])
for format_name, file_name, validate in (
    ("JSON", "false.out", verify_json),
    ("SSE", "true.out", verify_sse),
):
    try:
        with (responses / file_name).open(encoding="utf-8-sig") as body:
            validate(body)
    except ValueError as exc:
        sys.exit(f"ERROR: invalid {format_name} completion: {exc}")
PY

echo "Deployment verification OK: version=${version} model=${model}"
echo "This check assumes published declarations are already admitted; it does not create them."
