package attempt

import "github.com/inferbraid/inferbraid/sdk/go/plugin"

// ReplayPolicy contains the host-owned hard bounds for another upstream send.
type ReplayPolicy struct {
	ExplicitlyEnabled   bool
	TargetIdempotent    bool
	ProtocolIdempotent  bool
	DownstreamCommitted bool
	ForcedReject        bool
	MaxReplayBytes      int64
	ReplayBytes         int64
	RemainingAttempts   int
	WithinDeadline      bool
}

// CanReplay permits proven-not-sent retries within hard bounds. Sent or
// unknown outcomes additionally require explicit, target- and
// protocol-verifiable idempotency.
func CanReplay(evidence Evidence, policy ReplayPolicy) bool {
	if policy.DownstreamCommitted || policy.ForcedReject ||
		policy.RemainingAttempts <= 0 || !policy.WithinDeadline ||
		policy.ReplayBytes < 0 || policy.ReplayBytes > policy.MaxReplayBytes {
		return false
	}
	if evidence.State == plugin.SendStateNotSent && evidence.AllStepsNotSent {
		return true
	}
	if evidence.State != plugin.SendStateSent &&
		evidence.State != plugin.SendStateUnknown {
		return false
	}
	return policy.ExplicitlyEnabled &&
		policy.TargetIdempotent &&
		policy.ProtocolIdempotent
}
