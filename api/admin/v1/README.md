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
plugin configuration, so `redacted` remains false. Arbitrary declaration
configuration must not be used to store secrets. For legacy or malformed
persisted declarations, the export is not a storage integrity check.
