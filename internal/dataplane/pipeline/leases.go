package pipeline

import (
	"context"
	"errors"
)

// ErrLeaseUnavailable means the attempt lost a lease before completion.
var ErrLeaseUnavailable = errors.New("pipeline: attempt lease unavailable")

// MaintainLeases keeps the decision's leases alive until Finish joins renewal
// work. Hard lease expiry cancels the returned attempt context.
func (d *Decision) MaintainLeases(parent context.Context) context.Context {
	if d == nil || d.coordinator == nil {
		return parent
	}
	if d.coordinator.HasExpiredLease() {
		ctx, cancel := context.WithCancelCause(parent)
		cancel(ErrLeaseUnavailable)
		return ctx
	}
	return d.coordinator.Maintain(parent)
}
