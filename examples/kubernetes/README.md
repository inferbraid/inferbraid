# Kubernetes integration examples

Native InferBraid CRDs are owned by the Operator module (`operator/`).

## I-03 status

- Native CRD → Admin mapping and Programmed consistency: exercise via
  `make test-operator` (fake Admin / reconcile suite).
- Full kind/apiserver watch suites: optional and heavy; see `tests/k8s-e2e`
  skip reasons.
- **Gateway API Inference Extension and EPP/ext_proc are explicitly deferred**
  (O-03 / `internal/dataplane/epp`). Do not treat `operator/internal/gatewayapi`
  stubs as an I-03 deliverable.
