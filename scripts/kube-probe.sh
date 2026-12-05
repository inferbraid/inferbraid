#!/usr/bin/env bash
# Minimal HTTPS probe used by the Core container image for Kubernetes exec probes.
set -euo pipefail

url="${1:?probe URL is required}"
args=(--fail --silent --show-error --max-time "${PROBE_TIMEOUT_SECONDS:-3}")

if [[ "${PROBE_TLS:-1}" == "1" ]]; then
  args+=(--cacert "${PROBE_CA_FILE:?PROBE_CA_FILE is required when TLS is enabled}")
  if [[ -n "${PROBE_CERT_FILE:-}" && -n "${PROBE_KEY_FILE:-}" ]]; then
    args+=(--cert "$PROBE_CERT_FILE" --key "$PROBE_KEY_FILE")
  fi
fi

config=""
cleanup() {
  if [[ -n "$config" ]]; then
    rm -f "$config"
  fi
}
trap cleanup EXIT

# Health and readiness probes are intentionally minimal and public in strict
# mode. Do not read or forward the Admin token from a probe.
if [[ -n "${PROBE_TOKEN_FILE:-}" ]]; then
  echo "PROBE_TOKEN_FILE is not accepted by the minimal probe" >&2
  exit 1
fi

curl "${args[@]}" "$url" >/dev/null
