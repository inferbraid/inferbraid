# Control sync v1

The split control plane and data plane communicate over mTLS using JSON
HTTP requests. This is a runtime-to-runtime boundary, not the public Admin
or inference endpoint. Core does not support third-party peers on this
boundary.
[`sync.proto`](sync.proto) contains reserved gRPC service projections; the
generated stubs do not describe an available server or the HTTP envelope.

The live `POST /internal/control-sync/v1/exchange` request and successful
response are described by [`http-exchange.schema.json`](http-exchange.schema.json),
using its `#/$defs/request` and `#/$defs/response` entry points. The runtime
authenticates the peer and binds the connection to the instance and release
group. The first request sends `hello` without a `connectionId`; the response
supplies the connection ID for subsequent exchanges. `messages` holds logical
one-body values defined in [`messages.go`](messages.go). The schema checks
the identity fields and JSON types of each body. A shape-valid message still
needs runtime checks for its direction, session, scope, version, digest, and
current release or stream state.

`Hello.planVersions` advertises the supported execution-plan schemas for the
new session. An omitted or empty list denotes legacy `plan/v1`. A nonempty
list with no version the CP supports yields a `hello` NACK with
`no_common_plan_version`; the returned connection ID does not establish a
usable session. `HelloAck.selectedSyncVersion` selects the sync protocol,
not the plan format. See the [plan version rules](../../plan/v1/README.md)
for release compatibility and upgrade order.

Split DPs advertise `split-ingress@v1` in `hello.capabilities`. This only
filters incompatible peers. Missing support permits synchronization but
blocks admission. The CP must have served an authoritative revocation
refresh for this session and must validate the durable grant. The optional
response field `admission` binds that grant to `revocationWatermark`,
including an explicit zero. The DP rechecks the grant against its applied
plan, session, local watermark and independent refresh lifetime. Missing
evidence closes ingress. Never infer traffic isolation from a capability,
release status or successful exchange. See [deployment limits](../../../docs/features.md#split-gateway-admission-beta1-experimental).

`admission`, `planShards`, `callerKeys`, and `callerKeyAuthority` are siblings of
`messages`, not `ControlMessage` variants. Each shard's `payload` is a
separately base64-encoded fragment of the compiled plan, not a complete plan.
Decode the fragments separately, wait for every `index` for the same
`releaseId`, `total`, and `digest`, and join the decoded bytes in zero-based
index order. The runtime verifies the shard-set digest over those joined bytes
before decoding the plan. The [plan schema](../../plan/v1/plan.schema.json)
applies only to the assembled JSON. The plan's canonical digest is checked
separately. Upstream credential versions use a separate mTLS JSON endpoint,
`POST /internal/credential-delivery/v1/get-versions`.

The first request omits `callerKeyGeneration` to negotiate the
`callerKeyAuthority.protocol` value `ordered/v1`. The control plane responds
with `required`, without sending verification records. An ordered poll reports
the latest applied `callerKeyGeneration` and `callerKeyVersion`; zero
generation requests a baseline. The authority advances the generation in the
same Store transaction as each committed key change. The content version is
an unordered identity and can repeat at a newer generation.

`snapshot` carries the complete `callerKeys` view and matching proof of its
generation and version. `unchanged` confirms a matching cursor without
retransmitting keys. These are the only results that can refresh the data
plane's local authorization window; no freshness deadline is sent over the
wire. `unavailable` does not renew freshness, and `conflict` does not
authorize the inconsistent cursor. An older peer can still participate in
unrelated control sync, but a bare CallerKey snapshot is not authorization
proof for an ordered data plane.

Applying an accepted snapshot with no keys replaces the view with no keys.
The snapshot can contain salted verification material and authorization
metadata, but never raw caller secrets. It is independent of routing-plan
releases and credential delivery.

## Lossless unsigned integers

The `sync/v1` JSON representation is unchanged: `callerKeyVersion`,
`callerKeyGeneration`, and the `version` and `generation` fields in CallerKey
snapshots and authority proofs are unquoted unsigned decimal integer tokens
in the range `0` through `18446744073709551615`. The same rule applies to
the numeric `watermark` fields inside a decoded revocation snapshot, including
its records. The outer control message's stream `version` remains a string.

A reader must parse these number tokens directly to an unsigned 64-bit or
arbitrary-precision integer, reject values outside that range, and preserve
the exact value when comparing or writing it back. Do not pass through a
binary64 value (such as a JavaScript `Number`): `9007199254740993` and
`10000000000000000001` are valid tokens whose low bits would be lost. Writers
use decimal digits only, without a sign, fraction, exponent, or quotes.
JSON Schema checks the mathematical integer and range; token spelling is a
separate check. Core's split peers use typed Go `uint64` fields. This rule
also applies to non-Go internal readers; it does not advertise an alternate
wire encoding or a third-party peer API.
