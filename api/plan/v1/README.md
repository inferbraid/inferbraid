# Execution plan v1

[`plan.schema.json`](plan.schema.json) describes the live compiled plan: the
JSON object returned in an Admin preview, persisted with a release, and
delivered to a split data plane. It does not describe declarations, runtime
health or endpoint inventory, or the separate upstream credential delivery.
Passing structural validation does not make a plan publishable or admit traffic.

[`Plan.CanonicalJSON` and `Plan.ComputeDigest`](plan.go) define the digest
bytes and identity. The runtime first normalizes defaults and empty
collections, sorts unordered collections, and preserves the order of stages
and route targets. It canonicalizes each stage's raw JSON config, sets the
`digest` field to the **empty string** for hashing, and encodes the normalized
object with Go `encoding/json`. The identity is `sha256:` followed by the
lowercase SHA-256 hex of those bytes. The JSON schema alone does not specify
that encoding; hashing an arbitrary serialization of the plan is not equivalent.
The [static chat golden](../../../tests/contracts/testdata/static-chat/) locks
the current digest.

[`plan.proto`](plan.proto) is a non-live Protobuf projection. Neither binary
Protobuf nor ProtoJSON is used to deliver plans or compute their digest.
