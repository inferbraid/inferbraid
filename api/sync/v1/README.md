# Control sync v1

The split control plane and data plane communicate over mTLS using JSON
HTTP requests. This is a runtime-to-runtime boundary, not the public Admin
or inference endpoint and not a supported third-party gRPC carrier.
[`sync.proto`](sync.proto) contains reserved gRPC service projections; the
generated stubs do not describe an available server or the HTTP envelope.

The live `POST /internal/control-sync/v1/exchange` request and successful
response are described by [`http-exchange.schema.json`](http-exchange.schema.json),
using its `#/$defs/request` and `#/$defs/response` entry points. The runtime
authenticates the peer and binds the connection to the instance and release
group. The first request sends `hello` without a `connectionId`; the response
supplies the connection ID for subsequent exchanges. `messages` holds logical
one-body values defined in [`messages.go`](messages.go).

`Hello.planVersions` advertises the supported execution-plan schemas for the
new session. An omitted or empty list denotes legacy `plan/v1`. A nonempty
list with no version the CP supports yields a `hello` NACK with
`no_common_plan_version`; the returned connection ID does not establish a
usable session. `HelloAck.selectedSyncVersion` selects the sync protocol,
not the plan format. See the [plan version rules](../../plan/v1/README.md)
for release compatibility and upgrade order.

`planShards`, `callerKeys`, and `callerKeyAuthority` are **siblings of** `messages`, not
`ControlMessage` variants. Plan shard payloads are base64-encoded byte slices of
the compiled [plan JSON](../../plan/v1/plan.schema.json). A shard's `digest`
identifies the concatenated payload bytes; it is not the plan's canonical
digest. Upstream credential versions use a separate mTLS JSON endpoint,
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
