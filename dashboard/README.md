# InferBraid Dashboard (U-02)

Independent web console for the InferBraid Admin API. It does **not** talk to Kubernetes or the configuration Store; every action goes through the versioned Admin contract in `../api/admin/v1/`.

## Stack

- Vite + React + TypeScript
- Vitest + Testing Library (contract fixture tests)
- Hand-written typed client in `src/api/` aligned with `openapi.yaml` / `types.go`

## Develop

```bash
cd dashboard
npm install
# Optional: talk to a local Admin via Vite proxy (default http://127.0.0.1:8080)
npm run dev

# Demo mode without a live Admin (uses the in-memory Admin fixture)
VITE_USE_FIXTURE=1 npm run dev
```

Set `VITE_ADMIN_BASE_URL` when the UI is not same-origin with Admin.

## Test

```bash
npm test
# or from repo root:
make test-dashboard
```

Covered acceptance cases:

- form validation
- unauthorized reject
- publish accepted but not converged
- secret redaction / no browser persistence
- CRD source delete re-reconcile messaging
- Explain stub (full diagnostics deferred to I-03)

## OpenAPI client generation

Today the TypeScript DTOs and `AdminClient` are hand-maintained against `../api/admin/v1/openapi.yaml` and `../api/admin/v1/types.go`.

When generating a client, keep outputs under `dashboard/` only (do not change Core Go packages):

```bash
# Example (optional toolchain; not required for make test-dashboard):
npx openapi-typescript ../api/admin/v1/openapi.yaml -o src/api/generated/schema.ts
```

Replace or wrap `src/api/client.ts` with the generated client while preserving:

- bearer token held in memory only
- write-only credential `material` never echoed or stored
- `If-Match` / conflict handling that retains form drafts

## Views

| Tab | Behavior |
| --- | --- |
| Resources | Browse declarations with source badges; create entries, backend pools, model routes, and credentials; edit entry drafts, rotate credentials, and delete supported resources |
| Publish | Preview diff, publish, member apply status, readable failure reasons, convergence banner |
| Explain | Calls `POST /admin/v1/diagnostics/explain` (stub until I-03) |

Use **Resources → New resource** to add declarations. To configure a basic route, create an entry and a one-endpoint backend pool in the same namespace, then create a model route referencing both. If the pool needs authentication, create the credential first and reference its name from the pool. Credential material is the full upstream `Authorization` header value (including the scheme, if required).

Saving does not publish. Review the draft selection under **Publish**, preview the plan, and publish it separately. The new-resource form covers basic static routing; use the Admin API or CLI for advanced plugin, discovery, and multi-endpoint configuration.
