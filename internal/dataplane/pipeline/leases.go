package pipeline

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// ErrLeaseUnavailable means the attempt lost its lease before completion.
var ErrLeaseUnavailable = errors.New("pipeline: attempt lease unavailable")

// MaintainLeases keeps the decision's leases alive until Finish joins all
// renewal workers. An expired or unconfirmed lease cancels the one attempt.
func (d *Decision) MaintainLeases(parent context.Context) context.Context {
	if len(d.leases) == 0 {
		return parent
	}
	ctx, cancel := context.WithCancelCause(parent)
	d.stopRenewal = cancel
	d.renewals = &sync.WaitGroup{}
	now := time.Now()
	for _, handle := range d.leases {
		if !handle.lease.ExpiresAt.IsZero() && !handle.lease.ExpiresAt.After(now) {
			cancel(ErrLeaseUnavailable)
			return ctx
		}
	}
	for i := range d.leases {
		handle := &d.leases[i]
		if !handle.lease.ExpiresAt.IsZero() {
			d.renewals.Go(func() { handle.renew(ctx, cancel) })
		}
	}
	return ctx
}

func (h *leaseHandle) renew(ctx context.Context, cancel context.CancelCauseFunc) {
	for round := uint64(1); ctx.Err() == nil; round++ {
		before := h.lease
		wait := time.Until(before.ExpiresAt)
		if wait <= 0 {
			cancel(ErrLeaseUnavailable)
			return
		}
		timer := time.NewTimer(wait / 2)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		renewal, stop := context.WithDeadline(ctx, before.ExpiresAt)
		next, err := h.owner.RenewLease(plugin.WithCall(renewal, h.call), before,
			h.key+"/renew/"+strconv.FormatUint(round, 10))
		expired := renewal.Err() != nil || !time.Now().Before(before.ExpiresAt)
		stop()
		if err != nil || expired || next.ID != before.ID || next.Scope != before.Scope ||
			next.ResourceID != before.ResourceID || !next.ExpiresAt.After(before.ExpiresAt) {
			cancel(ErrLeaseUnavailable)
			return
		}
		h.lease = next
	}
}
