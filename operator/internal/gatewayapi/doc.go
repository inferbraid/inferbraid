// Package gatewayapi translates a declared subset of Gateway API and Gateway
// API Inference Extension objects into InferBraid Admin logical resources.
//
// Supported versions and fields are enumerated in SupportMatrix. Required
// fields outside that matrix produce explicit Issues; they are never dropped
// silently. Programmed=True is reserved for scenarios listed in the matrix.
//
// Translating InferencePool must not be read as a promise that the data plane
// supports EPP / ext_proc delegation. EPP is a separate dataplane capability
// owned by internal/dataplane/epp and is not programmed by this package.
//
// This package stays inside the Operator module and must not import Core
// internal packages. Watch/reconcile wiring into cmd/operator is deferred to
// I-03; callers can invoke Translate and EvaluateStatus directly.
package gatewayapi
