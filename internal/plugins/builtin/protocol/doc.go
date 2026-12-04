// Package protocol provides shared inference-adapter declarations, family
// compatibility checks, model-list encoding, and state-ownership helpers.
//
// D-02 / I-03 integration hooks (do not rewrite dataplane here):
//
//   - Declarer.Operations: publish-time and mount acceptance of declared
//     method/path/roles/capabilities/usage fields.
//   - ValidateFamilyCombo: reject unsupported entry→upstream feature
//     combinations before EncodeUpstream / send.
//   - EncodeModelsList / FilterVisibleModels: serve GET /v1/models from the
//     effective authorized catalog without an upstream model-list fetch.
//   - StateStore.ValidateInput / RegisterOutput: Responses must validate input
//     state refs before schedule and register ownership before the first
//     downstream delivery; registration failure must set UpstreamIntent=false
//     so the kernel never delivers or dials.
package protocol
