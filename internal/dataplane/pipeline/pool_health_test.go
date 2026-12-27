package pipeline

import (
	"context"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func recoveryFixture(t *testing.T, options PoolHealthOptions) (*Runner, DecisionRequest, func()) {
	t.Helper()
	now := time.Unix(1, 0)
	r := New()
	r.Health = NewPoolHealth(options)
	r.Health.now = func() time.Time { return now }
	pool := planv1.BackendPool{
		ID: "a", Kind: "self_hosted",
		StaticEndpoints: []planv1.StaticEndpoint{{
			ID: "one", Generation: "1", Selectable: true, Address: "https://example.test",
		}},
	}
	in := DecisionRequest{
		Plan:  planv1.Plan{Pools: []planv1.BackendPool{pool}},
		Entry: planv1.EntryMatch{EntryID: "chat"},
		Route: planv1.AuthorizedRoute{RouteKey: "model", PoolTargets: []planv1.PoolTarget{{PoolID: "a", Weight: 1}}},
	}
	for range r.Health.options.FailureThreshold {
		d := mustDecide(t, r, in)
		d.RecordTransportFailure()
		finishDecision(t, d)
	}
	if r.Health.Available("a") {
		t.Fatal("missing cooldown")
	}
	advance := func() { now = now.Add(r.Health.options.Cooldown) }
	advance()
	return r, in, advance
}

func mustDecide(t *testing.T, r *Runner, in DecisionRequest) Decision {
	t.Helper()
	d, err := r.Decide(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func finishDecision(t *testing.T, d Decision) {
	t.Helper()
	if err := d.Finish(t.Context(), plugin.FinishReasonFailed); err != nil {
		t.Fatal(err)
	}
}

func TestDefaultPoolRecovery(t *testing.T) {
	r, in, _ := recoveryFixture(t, PoolHealthOptions{})
	for range 2 {
		d := mustDecide(t, r, in)
		if r.Health.Available("a") {
			t.Fatal("extra probe")
		}
		d.RecordSuccess()
		finishDecision(t, d)
	}
	d := mustDecide(t, r, in)
	second := mustDecide(t, r, in)
	finishDecision(t, d)
	finishDecision(t, second)
}

func TestPoolProbeGeneration(t *testing.T) {
	r, in, advance := recoveryFixture(t, PoolHealthOptions{HalfOpenProbes: 2})
	late := mustDecide(t, r, in)
	failed := mustDecide(t, r, in)
	failed.RecordTransportFailure()
	finishDecision(t, failed)
	if r.Health.Available("a") {
		t.Fatal("probe fault must restart cooldown")
	}
	advance()
	first := mustDecide(t, r, in)
	second := mustDecide(t, r, in)
	late.RecordSuccess()
	finishDecision(t, late)
	if r.Health.Available("a") {
		t.Fatal("old completion freed a current probe")
	}
	first.RecordSuccess()
	first.RecordSuccess()
	finishDecision(t, first)
	third := mustDecide(t, r, in)
	if r.Health.Available("a") {
		t.Fatal("duplicate or stale success caused recovery")
	}
	second.RecordSuccess()
	finishDecision(t, second)
	third.RecordTransportFailure()
	finishDecision(t, third)
	if !r.Health.Available("a") {
		t.Fatal("late fault reopened pool")
	}
}

func TestPoolProbeEligibilityAndNeutralFinish(t *testing.T) {
	r, in, _ := recoveryFixture(t, PoolHealthOptions{})
	in.Route.RequiredCapabilities = []string{"streaming"}
	if _, err := r.Decide(t.Context(), in); err == nil {
		t.Fatal("unsupported capability")
	}
	in.Route.RequiredCapabilities = nil
	ep := &in.Plan.Pools[0].StaticEndpoints[0]
	ep.Selectable = false
	if _, err := r.Decide(t.Context(), in); err == nil {
		t.Fatal("no endpoint")
	}
	ep.Selectable = true
	in.Mode = plugin.CallModeExplain
	explain := mustDecide(t, r, in)
	if !r.Health.Available("a") {
		t.Fatal("explain reserved a probe")
	}
	finishDecision(t, explain)
	in.Mode = plugin.CallModeLive
	for _, reason := range []plugin.FinishReason{plugin.FinishReasonCanceled, plugin.FinishReasonFailed} {
		d := mustDecide(t, r, in)
		if err := d.Finish(t.Context(), reason); err != nil {
			t.Fatal(err)
		}
		d.RecordSuccess()
	}
	d := mustDecide(t, r, in)
	if r.Health.Available("a") {
		t.Fatal("neutral completion counted as success")
	}
	finishDecision(t, d)
}

type probeFailover struct{ plugin.Instance }

func (probeFailover) Failover(context.Context, plugin.FailoverInput) (plugin.FailoverResult, error) {
	return plugin.FailoverResult{NextPoolID: "a"}, nil
}

func TestUnselectedProbeAvailableForFailover(t *testing.T) {
	r, in, _ := recoveryFixture(t, PoolHealthOptions{})
	b := in.Plan.Pools[0]
	b.ID = "b"
	in.Plan.Pools = append(in.Plan.Pools, b)
	in.Route.PoolTargets = []planv1.PoolTarget{{PoolID: "b", Weight: 1}, {PoolID: "a", Weight: 1}}
	in.Plan.Stages = []planv1.Stage{{Stage: plugin.StageFailover, MountID: "retry", Scope: "route/chat/model", Config: []byte(`{"maxAttempts":2}`)}}
	r.L1Failovers = map[string]plugin.L1FailOverer{"retry": probeFailover{}}
	d := mustDecide(t, r, in)
	if d.Pool.ID != "b" || !r.Health.Available("a") {
		t.Fatal("unselected probe consumed")
	}
	next, err := r.Failover(t.Context(), d, "upstream_not_sent")
	if err != nil {
		t.Fatal(err)
	}
	if next.Pool.ID != "a" || r.Health.Available("a") {
		t.Fatal("retry missed reservation")
	}
	finishDecision(t, next)
	in.Route.PoolTargets = in.Route.PoolTargets[1:]
	finishDecision(t, mustDecide(t, r, in))
}

type probeAdmission struct {
	plugin.L1Admittor
	ready    chan struct{}
	start    chan struct{}
	released atomic.Int32
}

func (a *probeAdmission) Admit(ctx context.Context, in plugin.PoolAdmitInput) (plugin.AdmitResult, error) {
	if a.ready == nil {
		return plugin.AdmitResult{Rejected: true}, nil
	}
	a.ready <- struct{}{}
	select {
	case <-a.start:
	case <-ctx.Done():
		return plugin.AdmitResult{}, ctx.Err()
	}
	return plugin.AdmitResult{Lease: &plugin.Lease{ID: in.IdempotencyKey, Scope: plugin.LeaseScopePool}}, nil
}
func (a *probeAdmission) ReleaseLease(context.Context, plugin.Lease, string) error {
	a.released.Add(1)
	return nil
}
func (a *probeAdmission) OnFinish(context.Context, plugin.Lease, plugin.FinishReason) error {
	return nil
}

func TestConcurrentPoolProbes(t *testing.T) {
	r, in, _ := recoveryFixture(t, PoolHealthOptions{})
	const n = 32
	a := &probeAdmission{}
	r.L1Admittors = map[string]plugin.L1Admittor{"quota": a}
	in.Plan.Stages = []planv1.Stage{{Stage: plugin.StageAdmit, MountID: "quota", Scope: "route/chat/model"}}
	if _, err := r.Decide(t.Context(), in); err == nil || !r.Health.Available("a") {
		t.Fatal("rejected admission consumed probe")
	}
	a.ready = make(chan struct{}, n)
	a.start = make(chan struct{})
	results := make(chan Decision, n)
	for i := range n {
		in := in
		in.RequestID = strconv.Itoa(i)
		go func() {
			d, err := r.Decide(t.Context(), in)
			if err != nil && RoutingFailureReason(err) != "no_eligible_target" {
				t.Errorf("unexpected error: %v", err)
			}
			results <- d
		}()
	}
	deadline := time.After(3 * time.Second)
	for range n {
		select {
		case <-a.ready:
		case <-deadline:
			close(a.start)
			t.Fatal("admissions blocked")
		}
	}
	close(a.start)
	var winners []Decision
	for range n {
		if d := <-results; d.Pool.ID != "" {
			winners = append(winners, d)
		}
	}
	if len(winners) != 1 {
		t.Fatalf("winners=%d", len(winners))
	}
	if a.released.Load() != n-1 {
		t.Fatalf("losers released %d leases", a.released.Load())
	}
	finishDecision(t, winners[0])
	if a.released.Load() != n {
		t.Fatal("winning lease leaked")
	}
	finishDecision(t, mustDecide(t, r, in))
}
