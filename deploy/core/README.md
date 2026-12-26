# Kubernetes Core deployment

The rendered manifests start one control-plane (CP) replica and one data-plane
(DP) replica in release group `production`. Both run with `--production`.
`Recreate` prevents the default Service from routing to overlapping CPs during a
Deployment rollout and prevents overlapping DPs from using the same stable
identity. Upgrades can interrupt service; this is not an HA topology.

**Before every restart of a split CP with a populated Store**, provision an
[independent one-use witness](../../docs/split-recovery.md) and configure
`--recovery-socket` and `--recovery-generation`. The default manifests do
not provision this witness. Restarting them unchanged leaves the CP unready
with HTTP 503 on Admin `/readyz`, even when control `/healthz` succeeds.

## Required credentials

Create these objects in the deployment namespace before applying the manifests:

- `inferbraid-runtime-trust` ConfigMap: `ca.crt`, which contains the trusted CA
  certificates. Issue client certificates with the `ClientAuth` EKU.
- `inferbraid-control-tls` TLS Secret: the CP server certificate and private key
  (`tls.crt`, `tls.key`). The certificate needs `ServerAuth` and SANs for the
  Service hostname used by clients (e.g. `inferbraid-control-plane`) and IP
  `127.0.0.1` for the local HTTPS probes.
- `inferbraid-data-tls` TLS Secret: the DP's client certificate and key. For
  the supplied manifest the certificate's sole URI SAN must be
  `spiffe://inferbraid.com/dp/production/inferbraid-data-plane`. Scope each client
  certificate to one stable DP instance and release group. Use ASCII letters,
  digits, `.`, `_`, or `-` in each name; `.` and `..` are not valid names.
- `inferbraid-probe-tls` TLS Secret: a probe client certificate and key whose
  sole URI SAN is `spiffe://inferbraid.com/probe`. It can read health and
  readiness only and does not receive an Admin bearer token.
- `inferbraid-control-store` Secret: `dsn`, the control Store connection string.
- `inferbraid-wrapping-key` Secret: `key`, at least 32 bytes, used for stored
  upstream credentials.
- `inferbraid-admin` Secret: `token`, a non-development Admin bearer token.
  Admin clients also require a client certificate whose sole URI SAN is
  `spiffe://inferbraid.com/admin`. If you wire `--operator-token-file`, issue
  the Operator a separate `spiffe://inferbraid.com/operator` client certificate
  and the dedicated Operator token. The two roles cannot substitute for each
  other. Issuance and key rotation are not provided by these manifests.

## Scaling and failover

Do not scale the supplied Deployment replicas in place. To add DPs, provide
each instance its own stable service ID and matching certificate, for example
with separate Deployments and Secrets or a per-pod identity issuer. Multiple
CPs need a shared supported Store **and** definitive per-DP affinity: all
control exchanges, plan shard requests, and credential delivery for a live
session must reach the same CP. A normal multi-replica Kubernetes Service, even
one relying on client IP stickiness, is not that guarantee. For example, give
CPs stable individual endpoints and configure DPs with explicit CP URLs. If a
selected CP is lost, the DP must open a new session on its next endpoint.
Preserve the documented drain/isolation requirements during rolling upgrades.

## Before a production rollout

- Keep Admin, control sync, and metrics on the management network. Terminate
  caller TLS at a trusted ingress and block direct access to plaintext
  listeners. If you proxy the Dashboard, overwrite `X-Forwarded-Proto` there.
  Use `--production` and do not enable development bypasses. The split
  service identity headers without certificate SAN verification are for
  development only, not a substitute for mTLS client identity.
- Back up the Store and its wrapping key together. Validate restore, rollback,
  and draining on the chosen topology. The local PostgreSQL recovery probe
  measures withdrawal Store reopen, not infrastructure failover or restore.
- Run matching Core versions before serving CallerKey traffic with ordered
  synchronization. Do not mix old CallerKey writers with new controllers.
  Before upgrading, ensure each committed external pool has exactly one HTTPS
  endpoint. See the [plan compatibility rules](../../api/plan/v1/README.md).
- Run [`production-gate-v1`](../../scripts/verify-production-candidate.sh)
  with the checked candidate, real model backends, HTTP/2 ingress, and
  [workload and recovery thresholds](../../tests/perf/README.md#production-candidate-workload)
  for the target topology. Record the results before declaring production
  readiness; mock-backed CI and published artifacts do not establish it.
