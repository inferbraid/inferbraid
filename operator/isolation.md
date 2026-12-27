# Operator writer isolation (preview)

[中文](isolation.zh-CN.md)

Use the dedicated Core Operator token for one namespace (currently `default`) and one release group. Follow the [deployment notes](README.md#deploy-scaffolding) to adapt the sample namespace. Require TLS outside loopback. The token file is read at startup. Core checks the writer on each mutation and grants no draft delete. Every nonempty repair checks the complete snapshot and reads the Operator-only inventory before Secret reads or draft writes. Publication re-reads inventory. Invalid scopes or unsupported discovery block publication and preserve the committed plan. Static endpoints and same-namespace Pod selectors are supported. Service and EndpointSlice discovery are unavailable.

- Repeat `--credential-secret=key=token:value` with different Credential names. This example binds Credential `key` to Secret `token`, key `value`. Omission denies all. Mirror allowed Secret names in the Role's `resourceNames`. A GET returns the entire Secret. Isolate each material key in its own Secret, separate from the mounted Admin identity.
- [Optional unbound Roles](config/rbac/writers.yaml) limit updates to named, pre-created resources. Substitute reviewed names and bind to separate trusted identities. Target writers can redirect credentials. Restrict pool, route, plugin, Entry, Pod, label, workload, Secret and RBAC changes to trusted platform operators. Only the controller updates the five status subresources. Audit all effective grants because Kubernetes RBAC is additive. The sample cannot constrain cluster administrators or unrelated bindings.
- Freeze changes, stop the old writer, revoke its Admin access on every replica and remove its Kubernetes binding. Verify old writes fail and revisions stay fixed before restoring access for a replacement. Rotate the mounted token and restart Core and the controller with matching new credentials. For a single Core, stop it before replacing the token and verify rejection after restart, before resuming reconciliation. Do not assume hot reload or writer-generation transfer. Keep writes stopped if fencing is uncertain.
- Rotate the material Secret separately. Check a new immutable revision, one authorized mock call using the new marker, zero rejected calls upstream and no material in status or logs. After restart expect one fresh Credential projection because reads are redacted. Verify subsequent stable scans add no release. On failure freeze writes and verify the last admitted plan independently.

## Acceptance

Run from the repository root on a fresh authorized disposable cluster only. The suite modifies cluster resources.

```sh
INFERBRAID_TEST_KUBECONFIG=/path/to/disposable.yaml INFERBRAID_TEST_CORE_BINARY=/path/to/inferbraid make test-k8s-e2e
```

Separately repeat the rotation drill above. Check effective permissions with `kubectl --kubeconfig=/path/to/disposable.yaml auth can-i --as=system:serviceaccount:inferbraid-system:inferbraid-operator -n default get secret/token` after adapting the deployment. Expect yes for this GET and status update, no for other Secrets, listing Secrets and editing targets. Verify both maintainer identities cannot write status or each other's resources. Offline merged/split tests use simulated Kubernetes and local SQLite. They do not certify cluster RBAC, real token projection or high availability.

## Offline restart

Run [TestOfflineCore](README.md) on a Unix host with the current Core binary.
After plugin removal the fixture freezes the stopped SQLite authority in a
separate directory. Without evidence, split CP readiness returns 503
(`recovery_required`) and the rotated Operator cannot read the receipt (401).
A fresh generation and the Core CLI's one-use Unix socket witness from the
frozen copy restore readiness. Both split and merged (no witness) must
recover the same receipt, plan digest and inventory objects after rotation.
This local copy models [independent evidence](../docs/split-recovery.md)
only for this test. It cannot establish production source trust or fencing.
