# InferBraid Operator

This directory is an independent Go module for the optional Kubernetes
Operator. Kubernetes dependencies remain in this module; the Core module does
not import this module or `client-go`.

The Operator is a preview. Core tag releases publish Core only. `make ci`
runs this module's own checks; `make test-k8s-e2e` is an opt-in real-cluster
preview and is not a Core release gate. `operator/go.mod` uses a local replace
and is not a published module version.

O-01 provides:

- namespaced `inferbraid.com/v1alpha1` CRDs for `Entry`, `ModelRoute`,
  `BackendPool`, `PluginVersion`, and `Credential`;
- status subresources, Go API types, and a dynamic Kubernetes client;
- deterministic CRD-to-Admin DTO translation;
- a Kubernetes-independent public Admin HTTP client in `adminclient`;
- namespaced RBAC, an image, and deployment scaffolding.

The binary watches all five CRDs in `--watch-namespace` and periodically
re-lists them. It projects pools and same-namespace Secret keys through
Admin. After all declarations in a complete snapshot have been accepted, it
submits an explicit revision-pinned batch for `--release-group`. A batch
replaces the group's desired plan: dedicate the group to this namespace and
Operator, with no other writers or namespaces sharing the group.

For an `Entry`, use Core's route-key modes `by_model`, `by_path`, or
`passthrough`. The CRD still accepts legacy `prefix` and `exact` values for
existing objects, but the controller rejects them before writing drafts.

Set `spec.authMode` to `public` or `trusted` when publishing to production
Core. A `public` entry must have an active `spec.primaryAuth` plugin. Use
`trusted` only for an entry reached through a trusted boundary; if it omits
`spec.primaryAuth`, it must also omit authentication pipeline mounts.
`spec.authMode` is optional in Kubernetes for compatibility with existing
objects. The controller rejects an omitted mode before writing a draft.

`/healthz` reports process liveness. `/readyz` requires that the watches are
open and a complete reconcile has succeeded. CRD `Accepted` (draft accepted)
and `Programmed` (the committed plan is applied and admitted) are distinct.
The Operator never accesses the Core Store or writes workload resources.

Current Core limits:

- The current Core binding reserves the empty `default` namespace and the
  served release group. The controller checks the server-recorded CRD UID
  and generation. A status receipt alone cannot authorize a write.
  The controller never deletes Admin drafts. After a complete, nonempty
  Kubernetes list it reads the group inventory, pins the writer generation
  and base revision, and explicitly lists every omitted draft revision in
  `inventory.removed`. The next scan repeats these omissions, including after
  restart. Partial lists, rejected drafts and empty lists cannot clear a plan.
  A recreated name with another UID requires ownership resolution.
- Dynamic pools support same-namespace Pod selectors only. Service and
  EndpointSlice sources block the snapshot before drafts or publication.
  The Operator writes inventory through Admin with a bound writer generation;
  Core never queries Kubernetes. Pools that cannot initialize discovery report
  `DiscoveryNotReady`. Static endpoints are part of the `BackendPool` draft
  and need no discovery inventory endpoint. Gateway API Inference Extension and EPP are
  not provided.
- Secret rotation is detected by periodic reads of referenced Secret keys.
  Within one process, unchanged writes are deduplicated without retaining
  plaintext. On restart, Admin's redacted API cannot prove material equality,
  so a verified Credential may get a new immutable version.
- The server assigns release IDs. Look up a lost response by group and
  the original request ID, then use the returned release ID for status.
  A nonempty steady repair uses two group inventory reads (before writes and before release) and one release lookup
  in addition to group status and declaration reads.

See [writer isolation and rotation](isolation.md) · [中文](isolation.zh-CN.md).

## Test

```sh
make test-operator
```

The default test suite uses a fake Kubernetes client and an HTTP fixture
matching the running Core contract. It tests watch startup, list failure,
batch contents, static endpoints, Secret rotation, and readiness and status
transitions. The tests do not deploy to an external cluster.

For an offline check from this directory, use the current Core with the 0c machine
release API (including `release-inventory` and `release-requests`), a
temporary SQLite database, fake Kubernetes watches and a mock inference server.

```sh
(cd .. && make build)
INFERBRAID_TEST_CORE_BINARY="$PWD/../bin/inferbraid" go test ./cmd/operator -run '^TestOfflineCore$' -count=1
```

Both merged and split mTLS tests drop the initial and removal responses,
check recovery without duplicate POSTs, rotate a Secret, remove an unused
plugin and restart Core and the controller. A scoped group view with no
visible members cannot prove admission. In that case `Programmed` stays
false and the test verifies serving independently through the gateway.
Older servers without the inventory API block publication.
See [offline restart checks](isolation.md#offline-restart) for split recovery requirements.

To exercise the real API server and local Core together, point
`INFERBRAID_TEST_KUBECONFIG` to a fresh loopback envtest instance and
`INFERBRAID_TEST_CORE_BINARY` to a locally built `inferbraid`, then run:

```sh
go test ./cmd/operator -run '^TestControllerWithLocalAPIServerAndCore$' -count=1 -v
```

The test installs the five CRDs into the disposable API server and starts
merged Core with `--production` and a mock upstream. It verifies that a
`public` entry reaches the mock only for authenticated requests. It is
skipped when either variable is unset.

## Deploy scaffolding

Build the image from this directory with `make image`, then set the image and
Admin endpoint in `config/manager/deployment.yaml`. Install with:

```sh
kubectl apply -k config
```

Create `inferbraid-operator-control-plane-identity` with `token`, `ca.crt`,
`tls.crt`, and `tls.key` before starting the Deployment. The default RBAC
authorizes only `inferbraid-system`. For the current Core binding, watch
`default` instead. Install the
Role there, bind it to the Operator ServiceAccount, and set
`--watch-namespace` to exactly that namespace. A `Credential` can reference
only a Secret in its own namespace; Secret bytes are sent only as a
write-only Admin `CredentialWrite` and are never placed in CRD status.

Configure Core (merged or control-plane) with `--operator-token-file` and use
the same dedicated token via the Operator's `--identity-token-file`. The token
must not equal the Admin token or `test-token`. It can mirror declarations,
publish and inspect releases, read status, and maintain discovery, but cannot
log in to the Dashboard. Ordinary Admin credentials cannot assert CRD source
headers. In production split mode, issue the Operator a client certificate
with the sole URI SAN `spiffe://inferbraid.com/operator`; see the
[Core deployment notes](../deploy/core/README.md).
