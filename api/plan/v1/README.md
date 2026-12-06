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

The `plan/v1` normalization, canonical encoding, and digest algorithm are
frozen. A change that alters those bytes or requires an incompatible reader
needs a new schema version with its own canonical encoding and digest rules.
Do not reinterpret or rehash a stored `plan/v1` under newer rules. The
[control-sync](../../sync/v1/) shard checksum covers the original payload
bytes and is separate from the canonical plan digest.

## Plan versions during releases

The control plane (CP) compiles and publishes `plan/v1` in this release. The
data plane (DP) advertises its supported plan schemas in `Hello.planVersions`
for each control session. An omitted or empty repeated field means legacy
`plan/v1`. A nonempty advertisement must share at least one version with the
CP; it never implies support for `plan/v1`. Sync protocol version negotiation
is separate. The plan's own `schemaVersion` identifies the format; there is no
single plan version selected in `HelloAck`.

The CP checks the candidate's schema against every current admitted gate
member before sending `Prepare` and again before committing. A session receives
plan bytes and Prepare or Activate commands only for a schema it supports.
The DP verifies the schema and canonical digest before warming. Apply and
admission do not succeed for an unsupported schema. A replacement session
that cannot read a warming candidate fails that candidate if its member is
still in the gate; it does not revoke the existing admission or prove traffic
isolation. A member awaiting a compatible plan can keep exchanging non-plan
control messages.

If a new schema is introduced in a later release:

1. Upgrade the CPs to enforce the version gate and keep publishing `plan/v1`.
2. Roll out DPs that can read both the old and new schemas. Verify the current
   sessions of all admitted members; drain or confirm isolation for any
   remaining incompatible member before switching plan emission.
3. Enable the new schema only once all CPs and the admitted gate support it.
   Keep the old reader and digest implementation available for retained plans;
   rollback publishes a new revision with a schema the active members support.
   Before downgrading readers, restore a compatible desired revision and
   complete the corresponding rollout.

[`plan.proto`](plan.proto) is a non-live Protobuf projection. Neither binary
Protobuf nor ProtoJSON is used to deliver plans or compute their digest.
