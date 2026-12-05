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
# Optional: talk to a local Admin via Vite proxy (default http://127.0.0.1:9090)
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

| Menu | Behavior |
| --- | --- |
| Overview | Setup order and the difference between a saved draft and the live plan. **Add routing policy** walks credential → pool → entry → route |
| Entry / Model route / Backend pool / Credential / Plugin | One resource type per page, with a short guide and the next step. References are selects. The only publishable caller authentication in this build is `api-key@builtin`; JWT and Forward Auth are registered but deliberately not offered. Pools edit static endpoints; self-hosted pools offer publishable L2 presets (`healthy + least-request + pick`, optionally `prefix-cache`) saved as `l2Pipeline`; external pools have no L2. Routes edit weighted targets |
| Publish | Preview diff and issues. A successful preview with blocking issues, a `422`, or a changed group/base/declaration selection leaves Publish locked until a clean re-preview. Publish reuses the locked selection, shows per-member prepare/apply and convergence, and a **Drafts** marker appears after a save |
| Explain | Choose an existing entry and model, then call `POST /admin/v1/diagnostics/explain` (stub until I-03) |

The caller API key belongs on the entry. A credential is only the upstream `Authorization` value (including the scheme, if required) and is write-only. The console fixes listener=`data`, protocol=`openai-chat@builtin`, and the common operation default. Discovery bindings, external plugin artifacts, and revocation stay on the Admin API.

Access logs are not enabled by default. They are emitted asynchronously only when an Entry publishes an Observer mount such as `access-log@builtin`; an Entry without an Observer emits no access log.

Saving does not publish. Under **Publish**, run **Preview** first so the selection is locked, then **Publish**.
