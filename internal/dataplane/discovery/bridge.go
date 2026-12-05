package discovery

import (
	"fmt"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
)

// Bridge is the pull-driven host component that owns one local View and its
// renewal planner. The sync loop feeds it stream messages; new attempts read
// only through ForNewAttempt.
type Bridge struct {
	View     *View
	Planner  *RenewalPlanner
	MaxStale time.Duration
}

func NewBridge(clock Clock, validityCap, refreshAhead time.Duration) *Bridge {
	view := NewView(clock, validityCap)
	return &Bridge{
		View:     view,
		Planner:  NewRenewalPlanner(view, clock, RenewalConfig{RefreshAhead: refreshAhead}),
		MaxStale: validityCap,
	}
}

// BeginSession rotates accepted control sessions and abandons old refreshes.
func (b *Bridge) BeginSession(sessionGeneration string) {
	b.View.BeginSession(sessionGeneration)
	b.Planner.SessionRotated()
}

// Need declares whether a partition must be kept fresh for warmup, active
// selection, or drain bookkeeping.
func (b *Bridge) Need(scope syncv1.StreamScope, reason NeedReason, needed bool) {
	b.Planner.SetNeeded(scope, reason, needed)
}

// ApplyRefresh validates a refresh result against the local t0, then marks
// the owning refresh as succeeded or failed. Failed rounds keep their bounded
// backoff and never extend validity.
func (b *Bridge) ApplyRefresh(result syncv1.RefreshResult) error {
	err := b.View.ApplyRefresh(result)
	if err != nil {
		b.Planner.Failed(result.RefreshID)
		return err
	}
	b.Planner.Succeeded(result.RefreshID)
	return nil
}

// Snapshot applies an ordinary authoritative push. Such pushes never extend
// freshness and can never be answered by an old-session refresh.
func (b *Bridge) Snapshot(message syncv1.Snapshot) (*syncv1.Resync, error) {
	return b.View.ApplySnapshot(message)
}

// Delta applies a cursor-exact update and requests a scoped resync on gaps.
func (b *Bridge) Delta(message syncv1.Delta) (*syncv1.Resync, error) {
	return b.View.ApplyDelta(message)
}

// DueRefreshes returns bounded one-time refresh registrations for required
// scopes. The caller sends them through the control stream.
func (b *Bridge) DueRefreshes() []syncv1.Refresh {
	return b.Planner.Due()
}

// Endpoints returns the endpoint set usable by one new attempt. Established
// streams are intentionally independent of this view.
func (b *Bridge) Endpoints(scope syncv1.StreamScope, mode ExpiryMode) (AttemptView, error) {
	if b == nil || b.View == nil {
		return AttemptView{}, ErrUnknown
	}
	if _, known := b.View.Partition(scope); !known {
		return AttemptView{}, ErrUnknown
	}
	return b.View.ForNewAttempt(scope, mode, nil)
}

// RecheckEndpoint rejects an attempt when the selected endpoint generation is
// no longer present in the current fresh view.
func (b *Bridge) RecheckEndpoint(scope syncv1.StreamScope, endpoint Endpoint) error {
	attempt, err := b.View.ForNewAttempt(scope, Strict, nil)
	if err != nil {
		return err
	}
	for _, candidate := range attempt.Endpoints {
		if candidate.ID == endpoint.ID && candidate.Generation == endpoint.Generation &&
			candidate.Address == endpoint.Address {
			return nil
		}
	}
	return fmt.Errorf("discovery: endpoint %s@%s is no longer selectable", endpoint.ID, endpoint.Generation)
}
