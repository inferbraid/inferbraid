# Admin v1 contracts

[`openapi.yaml`](openapi.yaml) describes the live Admin HTTP API. The listener
and deployment notes on each operation matter: merged mode can explain a
request using its locally applied runtime, while split mode exposes
control-plane diagnostics and cannot run that simulation. The split Admin
listener requires mTLS; the optional `/metrics` listener has its own address.
The browser session API supports the Dashboard. Automation can use bearer
authentication directly without creating a session.

[`admin.proto`](admin.proto) reserves separate service and message shapes for
a possible Admin gRPC transport. No Admin gRPC server is wired, and the split
control plane's HTTP `/admin/v1/grpc-status` returns 501. HTTP request paths,
JSON shapes, numeric encodings, and response envelopes reflect the actual
REST handlers and need not match Protobuf JSON. For example, observation
acknowledgement returns the round ID, refresh IDs, and nested inventory in
REST. Changes to live REST documentation do not repurpose reserved Protobuf
fields or rewrite generated bindings.

## Preview plan schema

The [plan/v1 JSON Schema](../../plan/v1/plan.schema.json) is authoritative for
compiled plan JSON and canonical digest input. `PreviewResponse.plan` uses
self-contained OpenAPI 3.0 components so existing OpenAPI tools do not need
external-reference support, additional packaged files, or JSON Schema
2020-12 support. When changing the plan schema, keep the `ExecutionPlanV1`
components and the regression test in sync:

- Move `$defs` to named components and rewrite the local references.
- Use a single-value `enum` for `const`; use `allOf` when a reference has
  siblings. Add string types to the current string-only enum fields.
- Allow any inline plugin configuration JSON, including `null`. Preserve
  `contentEncoding` as an annotation, not a byte-format assertion.

`make test-contract` compares the projected components with the canonical
schema and validates handler output using the Core contract suite's OpenAPI loader.
OpenAPI tooling that parses numbers as floating point may not distinguish
adjacent values at 64-bit limits. Use the canonical schema and plan reader
where exact integer handling, canonicalization, or digest verification matters.

## Scope and redaction

Schemas describe supported wire data, not authorization or state-machine
rules. For example, a plugin body version must match its URL when supplied,
and discovery writes check the authenticated writer, generation, and current
inventory in authoritative state. Some invalid discovery requests rejected
by the authority itself currently produce a generic server error; the
schemas do not promise a 400 for every invalid request.

Snapshot export is namespace-scoped. It masks credential metadata values
other than normalized scope, omits credential material, and excludes caller
key secrets and verifiers. It does not generally redact declaration or
plugin configuration in the default export (`redacted: false`). The Dashboard
list request (`X-InferBraid-UI: 1`) receives a reduced view (`redacted: true`)
without mount configurations, endpoint addresses or free-form labels and
metadata. Authorized editing uses separate resource reads. Arbitrary declaration
configuration must not be used to store secrets. For legacy or malformed
persisted declarations, the export is not a storage integrity check.

## Confirming a release

Choose a group-scoped requestId before preview. POST the releaseGroup,
baseRevision, requestId and complete versioned selections to
`/admin/v1/releases/preview`. Without a key, preview remains a dry run.
To publish or roll back, POST those exact fields plus the returned
`previewRef` to `/admin/v1/releases`. Keep the order and spelling of
selections unchanged. The reference is local to the issuing process and
session. A restart, changed grant, candidate, dependency, membership
generation or baseline can require a new preview. A revoked dependency
returns 422. Clients must stop if an older server omits the reference.

After acceptance use `GET /admin/v1/releases/{id}`. If POST lost its
response, use `GET /admin/v1/release-requests?releaseGroup=default&requestId=example`.
The lookup requires read and creation permissions under the original grant.
It returns the release identity and current state, without plan bytes.
Treat 404 during an uncertain write as unconfirmed. Never mint another key
automatically. Retrying the exact original input returns the accepted release.
Different input under an accepted key conflicts. A release ID and a request
key have separate roles even when their strings coincide.

On a preview conflict the CLI checks the original key with an optional
`intentDigest` query parameter. It is the lowercase SHA-256 hex digest of
Go v1 JSON for the exact release request without `previewRef`. Recovery
requires `intentMatched: true` from the authorized lookup. Older records
without this proof, changed inputs and older servers that ignore the query
cannot confirm a match. No second publication is attempted.

## Exclusive writers

The current writer can read `GET /admin/v1/release-inventory?releaseGroup=default`.
After a successful complete source relist and all mirror writes, compare the
returned objects against live identities and exact revisions. Stop on
partial lists, uncertain deletions, missing receipts or failed writes.
The control plane verifies mirror membership and provenance. It cannot
observe the source list and relies on the exclusive writer for deletion
intent. A writer must independently verify absence before marking a removal.

Submit the returned baseRevision, a stable requestId, releaseGroup and
nonempty selections with `inventory: {"writerGeneration":1,"removed":[]}`
using the returned generation. Each protected receipt must occur exactly
once in selections or removed. Removed items are full ResourceSelection
values and must remain in removed on later submissions while absent.
They leave the plan only. Their drafts and ownership remain protected.
Legacy writers can still submit all receipts without inventory. They cannot
retire members. An empty group requires a separate authorized exit.

Inventory uses the public kind `Credential`. Both `GET /admin/v1/status`
and `GET /admin/v1/release-groups/{group}/status` return the exclusive
writer's group projection. Match releaseGroup, committedRevision and
committedPlanDigest to the target before reading `admission.admittedMembers`
and `admission.appliedMembers`. Require both counts to be equal and positive.
Missing evidence is unknown. Empty legacy collections contain no member data.
These counts do not prove observed traffic.
