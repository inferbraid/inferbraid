package attempt_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/dataplane/attempt"
	"github.com/inferbraid/inferbraid/internal/testutil"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestCoordinatorAdmitsRequestOnceAndPreservesPoolLeaseOnSamePoolReselect(t *testing.T) {
	clock := testutil.NewVirtualClock(time.Unix(10_000, 0))
	owner := &fakeLeaseOwner{}
	coordinator := attempt.NewCoordinator(
		context.Background(), "request-1", clock,
		attempt.Authorization{Endpoints: map[string]map[string]string{
			"pool-a": {"ep-1": "g1", "ep-2": "g1"},
		}},
	)
	requestCalls := 0
	acquireRequest := func(_ context.Context, key string) (plugin.AdmitResult, error) {
		requestCalls++
		return leaseResult("request-lease", plugin.LeaseScopeRequest, "request-1", key, clock.Now()), nil
	}
	if err := coordinator.RequestAdmit(context.Background(), "request-admit", "plugin-v1", owner, acquireRequest); err != nil {
		t.Fatal(err)
	}
	if err := coordinator.RequestAdmit(context.Background(), "request-admit", "plugin-v1", owner, acquireRequest); err != nil {
		t.Fatal(err)
	}
	if requestCalls != 1 {
		t.Fatalf("request admission calls = %d, want 1", requestCalls)
	}

	poolCalls := 0
	acquirePool := func(_ context.Context, key string) (plugin.AdmitResult, error) {
		poolCalls++
		return leaseResult("pool-lease", plugin.LeaseScopePool, "pool-a", key, clock.Now()), nil
	}
	if err := coordinator.EnterPool(context.Background(), "pool-a", "pool-admit", "plugin-v1", owner, acquirePool); err != nil {
		t.Fatal(err)
	}
	if err := coordinator.ReserveEndpoint(context.Background(), "pool-a", "ep-1", "g1", "attempt-1", "reserve", "plugin-v1", owner,
		func(_ context.Context, key string) (plugin.AdmitResult, error) {
			return leaseResult("endpoint-1", plugin.LeaseScopeEndpoint, "ep-1", key, clock.Now()), nil
		}); err != nil {
		t.Fatal(err)
	}
	if err := coordinator.ReserveEndpoint(context.Background(), "pool-a", "ep-2", "g1", "attempt-2", "reserve", "plugin-v1", owner,
		func(_ context.Context, key string) (plugin.AdmitResult, error) {
			return leaseResult("endpoint-2", plugin.LeaseScopeEndpoint, "ep-2", key, clock.Now()), nil
		}); err != nil {
		t.Fatal(err)
	}
	if poolCalls != 1 {
		t.Fatalf("same-pool reselect acquired %d pool leases", poolCalls)
	}
	if got := owner.releasedIDs(); len(got) != 1 || got[0] != "endpoint-1" {
		t.Fatalf("same-pool release order = %v", got)
	}
}

func TestCoordinatorCrossPoolReleasesAttemptThenPoolAndRejectsUnauthorizedFallback(t *testing.T) {
	clock := testutil.NewVirtualClock(time.Unix(11_000, 0))
	owner := &fakeLeaseOwner{}
	coordinator := attempt.NewCoordinator(
		context.Background(), "request-1", clock,
		attempt.Authorization{Endpoints: map[string]map[string]string{
			"pool-a": {"ep-a": "g1"},
			"pool-b": {"ep-b": "g2"},
		}},
	)
	acquire := func(id string, scope plugin.LeaseScope, resource string) attempt.AcquireLease {
		return func(_ context.Context, key string) (plugin.AdmitResult, error) {
			return leaseResult(id, scope, resource, key, clock.Now()), nil
		}
	}
	if err := coordinator.EnterPool(context.Background(), "pool-a", "pool", "plugin-v1", owner,
		acquire("pool-a-lease", plugin.LeaseScopePool, "pool-a")); err != nil {
		t.Fatal(err)
	}
	if err := coordinator.ReserveEndpoint(context.Background(), "pool-a", "ep-a", "g1", "attempt-1", "endpoint", "plugin-v1", owner,
		acquire("ep-a-lease", plugin.LeaseScopeEndpoint, "ep-a")); err != nil {
		t.Fatal(err)
	}

	if err := coordinator.EnterPool(context.Background(), "pool-forbidden", "pool", "plugin-v1", owner,
		acquire("forbidden", plugin.LeaseScopePool, "pool-forbidden")); !errors.Is(err, attempt.ErrUnauthorizedFallback) {
		t.Fatalf("unauthorized fallback = %v", err)
	}
	if got := owner.releasedIDs(); len(got) != 0 {
		t.Fatalf("unauthorized fallback disturbed valid leases: %v", got)
	}

	if err := coordinator.EnterPool(context.Background(), "pool-b", "pool", "plugin-v1", owner,
		acquire("pool-b-lease", plugin.LeaseScopePool, "pool-b")); err != nil {
		t.Fatal(err)
	}
	if got := owner.releasedIDs(); len(got) != 2 ||
		got[0] != "ep-a-lease" || got[1] != "pool-a-lease" {
		t.Fatalf("cross-pool release order = %v", got)
	}
}

func TestCoordinatorPinsOriginalOwnerAndHardExpiryCancelsStream(t *testing.T) {
	clock := testutil.NewVirtualClock(time.Unix(12_000, 0))
	original := &fakeLeaseOwner{}
	replacement := &fakeLeaseOwner{}
	coordinator := attempt.NewCoordinator(
		context.Background(), "request-1", clock,
		attempt.Authorization{Endpoints: map[string]map[string]string{"pool-a": {}}},
	)
	if err := coordinator.EnterPool(context.Background(), "pool-a", "pool", "plugin-v1", original,
		func(_ context.Context, key string) (plugin.AdmitResult, error) {
			result := leaseResult("pool-lease", plugin.LeaseScopePool, "pool-a", key, clock.Now())
			result.Lease.ExpiresAt = clock.Now().Add(5 * time.Second)
			return result, nil
		}); err != nil {
		t.Fatal(err)
	}
	coordinator.SetCurrentOwner("pool", "plugin-v2", replacement)
	clock.Advance(5 * time.Second)
	select {
	case <-coordinator.Context().Done():
	case <-time.After(time.Second):
		t.Fatal("hard lease expiry did not cancel associated stream")
	}
	if err := coordinator.Finish(context.Background(), plugin.FinishReasonTimeout); err != nil {
		t.Fatal(err)
	}
	if got := original.releasedIDs(); len(got) != 1 || got[0] != "pool-lease" {
		t.Fatalf("original owner releases = %v", got)
	}
	if got := replacement.releasedIDs(); len(got) != 0 {
		t.Fatalf("replacement owner handled old lease: %v", got)
	}
}

func TestCoordinatorRejectsDuplicateLeaseAndUsesDistinctRenewalKeys(t *testing.T) {
	clock := testutil.NewVirtualClock(time.Unix(12_500, 0))
	owner := &fakeLeaseOwner{}
	coordinator := attempt.NewCoordinator(
		context.Background(), "request-1", clock,
		attempt.Authorization{Endpoints: map[string]map[string]string{"pool-a": {}}},
	)
	acquire := func(_ context.Context, key string) (plugin.AdmitResult, error) {
		return leaseResult("shared-lease", plugin.LeaseScopeRequest, "request-1", key, clock.Now()), nil
	}
	if err := coordinator.RequestAdmit(context.Background(), "admit-a", "plugin-v1", owner, acquire); err != nil {
		t.Fatal(err)
	}
	if err := coordinator.RequestAdmit(context.Background(), "admit-b", "plugin-v1", owner, acquire); !errors.Is(err, attempt.ErrDuplicateLease) {
		t.Fatalf("duplicate lease = %v", err)
	}
	if err := coordinator.Renew(context.Background(), "shared-lease", 1); err != nil {
		t.Fatal(err)
	}
	if err := coordinator.Renew(context.Background(), "shared-lease", 2); err != nil {
		t.Fatal(err)
	}
	keys := owner.renewalKeys()
	if len(keys) != 2 || keys[0] == keys[1] {
		t.Fatalf("renewal idempotency keys = %v", keys)
	}
	if err := coordinator.Finish(context.Background(), plugin.FinishReasonCompleted); err != nil {
		t.Fatal(err)
	}
	if got := owner.releasedIDs(); len(got) != 1 {
		t.Fatalf("duplicate lease released %d times", len(got))
	}
}

func TestReplayPolicyIsConservativeAcrossCommitRejectAndBounds(t *testing.T) {
	base := attempt.ReplayPolicy{
		ExplicitlyEnabled: true, TargetIdempotent: true, ProtocolIdempotent: true,
		MaxReplayBytes: 1024, ReplayBytes: 128, RemainingAttempts: 1,
		WithinDeadline: true,
	}
	for _, state := range []plugin.SendState{plugin.SendStateSent, plugin.SendStateUnknown} {
		evidence := attempt.Evidence{SendEvidence: plugin.SendEvidence{State: state}}
		if !attempt.CanReplay(evidence, base) {
			t.Fatalf("idempotent replay rejected for %s", state)
		}
	}
	evidence := attempt.Evidence{SendEvidence: plugin.SendEvidence{State: plugin.SendStateUnknown}}
	tests := []attempt.ReplayPolicy{
		func() attempt.ReplayPolicy { p := base; p.ExplicitlyEnabled = false; return p }(),
		func() attempt.ReplayPolicy { p := base; p.DownstreamCommitted = true; return p }(),
		func() attempt.ReplayPolicy { p := base; p.ForcedReject = true; return p }(),
		func() attempt.ReplayPolicy { p := base; p.ReplayBytes = 2048; return p }(),
		func() attempt.ReplayPolicy { p := base; p.RemainingAttempts = 0; return p }(),
		func() attempt.ReplayPolicy { p := base; p.WithinDeadline = false; return p }(),
	}
	for index, policy := range tests {
		if attempt.CanReplay(evidence, policy) {
			t.Fatalf("unsafe replay policy %d was allowed", index)
		}
	}
	notSent := attempt.Evidence{SendEvidence: plugin.SendEvidence{
		State: plugin.SendStateNotSent, AllStepsNotSent: true,
	}}
	policy := base
	policy.ExplicitlyEnabled = false
	policy.TargetIdempotent = false
	policy.ProtocolIdempotent = false
	if !attempt.CanReplay(notSent, policy) {
		t.Fatal("proven not-sent retry was rejected")
	}
}

func TestCoordinatorMaintainRenewsShortLeaseBeforeHardExpiry(t *testing.T) {
	owner := &fakeLeaseOwner{}
	coordinator := attempt.NewCoordinator(
		context.Background(), "short-lease", nil,
		attempt.Authorization{Endpoints: map[string]map[string]string{"pool-a": {}}},
	)
	if err := coordinator.EnterPool(context.Background(), "pool-a", "pool", "plugin-v1", owner,
		func(_ context.Context, key string) (plugin.AdmitResult, error) {
			result := leaseResult("pool-lease", plugin.LeaseScopePool, "pool-a", key, time.Now())
			result.Lease.ExpiresAt = time.Now().Add(300 * time.Millisecond)
			return result, nil
		}); err != nil {
		t.Fatal(err)
	}
	maintained := coordinator.Maintain(context.Background())
	deadline := time.After(2 * time.Second)
	for len(owner.renewalKeys()) == 0 {
		select {
		case <-deadline:
			t.Fatal("short lease was not renewed before hard expiry")
		case <-time.After(10 * time.Millisecond):
		}
	}
	select {
	case <-maintained.Done():
		t.Fatal("lease context was canceled during renewal")
	default:
	}
	if err := coordinator.Finish(context.Background(), plugin.FinishReasonCompleted); err != nil {
		t.Fatal(err)
	}
}

func leaseResult(
	id string,
	scope plugin.LeaseScope,
	resource, key string,
	now time.Time,
) plugin.AdmitResult {
	return plugin.AdmitResult{Lease: &plugin.Lease{
		ID: id, Scope: scope, ResourceID: resource,
		IdempotencyKey: key, ExpiresAt: now.Add(time.Minute),
	}}
}

type fakeLeaseOwner struct {
	mu       sync.Mutex
	released []string
	finished []string
	renewed  []string
}

func (f *fakeLeaseOwner) RenewLease(_ context.Context, lease plugin.Lease, key string) (plugin.Lease, error) {
	f.mu.Lock()
	f.renewed = append(f.renewed, key)
	f.mu.Unlock()
	lease.IdempotencyKey = key
	return lease, nil
}

func (f *fakeLeaseOwner) ReleaseLease(_ context.Context, lease plugin.Lease, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.released = append(f.released, lease.ID)
	return nil
}

func (f *fakeLeaseOwner) OnFinish(_ context.Context, lease plugin.Lease, _ plugin.FinishReason) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.finished = append(f.finished, lease.ID)
	return nil
}

func (f *fakeLeaseOwner) releasedIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.released...)
}

func (f *fakeLeaseOwner) renewalKeys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.renewed...)
}

func TestMaintainStartsRenewalOnFirstLeaseAfterPoolSwitch(t *testing.T) {
	ctx := t.Context()
	c := attempt.NewCoordinator(ctx, "switch", nil, attempt.Authorization{Endpoints: map[string]map[string]string{"a": {}, "b": {}}})
	owner := &fakeLeaseOwner{}
	if err := c.EnterPool(ctx, "a", "quota", "v1", owner, func(context.Context, string) (plugin.AdmitResult, error) {
		return plugin.AdmitResult{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	maintained := c.Maintain(ctx)
	if err := c.EnterPool(ctx, "b", "quota", "v1", owner, func(_ context.Context, key string) (plugin.AdmitResult, error) {
		result := leaseResult("backup", plugin.LeaseScopePool, "b", key, time.Now())
		result.Lease.ExpiresAt = time.Now().Add(time.Second)
		return result, nil
	}); err != nil {
		t.Fatal(err)
	}
	if maintained != c.Maintain(ctx) {
		t.Fatal("attempt context changed")
	}
	deadline := time.After(2 * time.Second)
	for len(owner.renewalKeys()) == 0 {
		select {
		case <-maintained.Done():
			t.Fatal("lease expired")
		case <-deadline:
			t.Fatal("late lease never renewed")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := c.Finish(ctx, plugin.FinishReasonCompleted); err != nil {
		t.Fatal(err)
	}
	if got := owner.releasedIDs(); len(got) != 1 || got[0] != "backup" {
		t.Fatalf("released %v", got)
	}
}
