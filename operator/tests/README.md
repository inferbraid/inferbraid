# Operator O-02 reconcile tests

These suites exercise the reconcile and discovery helpers with in-process
Admin fakes. The binary wiring tests in `cmd/operator` also cover watches,
release retry, status updates, and Secret rotation against a fake Kubernetes
client and an HTTP fixture matching the running Core contract.

## Run

```sh
make test-operator
```

Optional skip gate for environments that insist on kind:

```sh
INFERBRAID_REQUIRE_KIND=1 go test ./tests/...
```

## Remaining for I-03 / `make test-k8s-e2e`

The opt-in test described in the [Operator README](../README.md) runs the
controller against a local envtest API server with all five CRDs, the deployed
Kubernetes Role, a merged Core in production mode, and a mock upstream. It is
separate from the root kind suite.

Remaining: kind and multi-member status coverage, live-cluster verification of
authoritative dynamic inventory and binding handoff, and Admin ownership-aware
deletion/recreate. Gateway API Inference Extension and EPP remain out of scope.
