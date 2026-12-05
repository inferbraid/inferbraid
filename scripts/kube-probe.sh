#!/bin/sh
# Minimal HTTPS probe used by the Core container image for Kubernetes exec probes.
set -eu

url="${1:?probe URL is required}"
set -- --fail --silent --show-error --max-time "${PROBE_TIMEOUT_SECONDS:-3}"

if [ "${PROBE_TLS:-1}" = "1" ]; then
  set -- "$@" --cacert "${PROBE_CA_FILE:?PROBE_CA_FILE is required when TLS is enabled}" \
    --cert "${PROBE_CERT_FILE:?PROBE_CERT_FILE is required when TLS is enabled}" \
    --key "${PROBE_KEY_FILE:?PROBE_KEY_FILE is required when TLS is enabled}"
fi

# Health and readiness probes are intentionally minimal and public in strict
# mode. Do not read or forward the Admin token from a probe.
if [ -n "${PROBE_TOKEN_FILE:-}" ]; then
  echo "PROBE_TOKEN_FILE is not accepted by the minimal probe" >&2
  exit 1
fi

exec curl "$@" "$url" >/dev/null
