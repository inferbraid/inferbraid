// Package upstream hosts builtin UpstreamExecutor plugins and the versioned
// execution-plan helpers they share.
//
// # Compiler and I-03 hooks
//
// The control-plane compiler (and DP warmup) must call
// plans.Registry.Require before accepting a mount that produces or consumes a
// plan type. Missing registration is a hard reject at compile or warmup; it is
// not deferred to the request path.
//
// After L2 Pick returns PlanType + ExecutionPlan bytes, the dataplane kernel
// (I-03 wiring) must:
//  1. Decode and validate the plan with plans.Validate* against the granted Pool
//     (same pool, matching generations, reachable endpoints, credential binding).
//  2. Dispatch http-single-endpoint/v1 through httpexec via the host transport.
//  3. Dispatch prefill-decode/v1 through pdexec.ExecuteValidated with a host
//     MultiStepTransport that owns dial, credential injection, and reservations.
//
// This package does not rewrite httpserver/pipeline; those owners consume the
// hooks above. Production engine handoff dialects are not inferred from the
// mock-pd/v1 reference implementation.
package upstream
