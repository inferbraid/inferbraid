package pdexec_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/upstream/pdexec"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/upstream/plans"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type fakeTransport struct {
	mu sync.Mutex

	reserveOrder  []string
	stepOrder     []string
	releaseOrder  []string
	reserveErr    error
	prefillResult pdexec.StepResult
	prefillErr    error
	decodeResult  pdexec.StepResult
	decodeErr     error
	releaseErr    error
	decodeCalls   int
}

func (f *fakeTransport) Reserve(_ context.Context, plan plans.PrefillDecodeV1) ([]pdexec.Reservation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reserveOrder = append(f.reserveOrder, plan.Prefill.EndpointID, plan.Decode.EndpointID)
	if f.reserveErr != nil {
		return nil, f.reserveErr
	}
	return []pdexec.Reservation{
		{Role: plans.RolePrefill, EndpointID: plan.Prefill.EndpointID, Generation: plan.Prefill.Generation, LeaseID: "lease-p"},
		{Role: plans.RoleDecode, EndpointID: plan.Decode.EndpointID, Generation: plan.Decode.Generation, LeaseID: "lease-d"},
	}, nil
}

func (f *fakeTransport) ExecuteStep(_ context.Context, step pdexec.StepRequest) (pdexec.StepResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stepOrder = append(f.stepOrder, step.Role)
	switch step.Role {
	case plans.RolePrefill:
		return f.prefillResult, f.prefillErr
	case plans.RoleDecode:
		f.decodeCalls++
		return f.decodeResult, f.decodeErr
	default:
		return pdexec.StepResult{}, errors.New("unknown role")
	}
}

func (f *fakeTransport) Release(_ context.Context, reservations []pdexec.Reservation) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range reservations {
		f.releaseOrder = append(f.releaseOrder, r.Role)
	}
	return f.releaseErr
}

func samplePlan() plans.PrefillDecodeV1 {
	return plans.PrefillDecodeV1{
		SchemaVersion: plans.PlanPrefillDecodeV1,
		PoolID:        "pool-a",
		Prefill:       plans.RoleBinding{Role: plans.RolePrefill, EndpointID: "ep-p", Generation: "g1"},
		Decode:        plans.RoleBinding{Role: plans.RoleDecode, EndpointID: "ep-d", Generation: "g2"},
		Handoff:       plans.HandoffSpec{EngineProtocol: plans.EngineMockPDV1},
	}
}

func sampleGranted() plans.GrantedPool {
	return plans.GrantedPool{
		PoolID: "pool-a",
		Endpoints: map[string]string{
			"ep-p": "g1",
			"ep-d": "g2",
		},
	}
}

func newExec(t *testing.T, transport *fakeTransport) *pdexecInstance {
	t.Helper()
	inst, err := (pdexec.Factory{Transport: transport}).Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inst.Close(context.Background()) })
	typed, ok := inst.(interface {
		ExecuteValidated(context.Context, pdexec.ValidatedInput) (pdexec.Result, error)
	})
	if !ok {
		t.Fatal("missing ExecuteValidated")
	}
	return &pdexecInstance{typed}
}

type pdexecInstance struct {
	exec interface {
		ExecuteValidated(context.Context, pdexec.ValidatedInput) (pdexec.Result, error)
	}
}

func TestHandoffOrderAndReverseRelease(t *testing.T) {
	t.Parallel()

	transport := &fakeTransport{
		prefillResult: pdexec.StepResult{
			SendEvidence: plugin.SendEvidence{State: plugin.SendStateSent},
			StatusCode:   200,
			HandoffToken: "tok-1",
			Body:         []byte(`{"role":"prefill"}`),
		},
		decodeResult: pdexec.StepResult{
			SendEvidence: plugin.SendEvidence{State: plugin.SendStateSent},
			StatusCode:   200,
			Headers:      map[string]string{"Content-Type": "text/event-stream"},
			Body:         []byte("data: ok\n\n"),
		},
	}
	exec := newExec(t, transport)
	res, err := exec.exec.ExecuteValidated(context.Background(), pdexec.ValidatedInput{
		Plan: samplePlan(), Granted: sampleGranted(), AttemptID: "a1", Body: []byte(`{"prompt":"hi"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != 200 {
		t.Fatalf("status = %d", res.StatusCode)
	}
	if got := stringsJoin(transport.stepOrder); got != "prefill,decode" {
		t.Fatalf("step order = %s", got)
	}
	if got := stringsJoin(transport.releaseOrder); got != "decode,prefill" {
		t.Fatalf("release order = %s (want reverse)", got)
	}
	if res.SendEvidence.State != plugin.SendStateSent {
		t.Fatalf("evidence = %+v", res.SendEvidence)
	}
}

func TestPartialPrefillFailureDoesNotDecode(t *testing.T) {
	t.Parallel()

	transport := &fakeTransport{
		prefillResult: pdexec.StepResult{
			SendEvidence: plugin.SendEvidence{State: plugin.SendStateSent, AllStepsNotSent: false},
			StatusCode:   500,
			Body:         []byte("boom"),
		},
	}
	exec := newExec(t, transport)
	res, err := exec.exec.ExecuteValidated(context.Background(), pdexec.ValidatedInput{
		Plan: samplePlan(), Granted: sampleGranted(),
	})
	if err == nil {
		t.Fatal("expected prefill failure")
	}
	if transport.decodeCalls != 0 {
		t.Fatalf("decode must not run after prefill failure; calls=%d", transport.decodeCalls)
	}
	if res.SendEvidence.State == plugin.SendStateNotSent || res.SendEvidence.AllStepsNotSent {
		t.Fatalf("partial failure must not report not_sent: %+v", res.SendEvidence)
	}
	if got := stringsJoin(transport.releaseOrder); got != "decode,prefill" {
		t.Fatalf("release order = %s", got)
	}
}

func TestRejectsCrossPoolPlan(t *testing.T) {
	t.Parallel()

	transport := &fakeTransport{}
	exec := newExec(t, transport)
	granted := sampleGranted()
	granted.PoolID = "other"
	_, err := exec.exec.ExecuteValidated(context.Background(), pdexec.ValidatedInput{
		Plan: samplePlan(), Granted: granted,
	})
	if err == nil {
		t.Fatal("expected pool scope rejection")
	}
	if len(transport.reserveOrder) != 0 {
		t.Fatal("must not reserve outside granted pool")
	}
}

func TestExecuteSPIRequiresValidatedPath(t *testing.T) {
	t.Parallel()

	inst, err := (pdexec.Factory{Transport: &fakeTransport{}}).Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = inst.(plugin.UpstreamExecutor).Execute(context.Background(), plugin.ExecuteInput{
		PlanType: plans.PlanPrefillDecodeV1,
	})
	if err == nil {
		t.Fatal("expected validated_plan_required")
	}
}

func TestCreateRequiresTransport(t *testing.T) {
	t.Parallel()
	_, err := (pdexec.Factory{}).Create(context.Background(), nil)
	if err == nil {
		t.Fatal("expected missing transport")
	}
}

func TestWarmupRejectUnregistered(t *testing.T) {
	t.Parallel()
	empty := plans.NewRegistry()
	if err := pdexec.WarmupRejectUnregistered(empty, plans.PlanPrefillDecodeV1); err == nil {
		t.Fatal("expected rejection")
	}
	if err := pdexec.WarmupRejectUnregistered(plans.DefaultRegistry(), plans.PlanPrefillDecodeV1); err != nil {
		t.Fatal(err)
	}
}

func stringsJoin(parts []string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += ","
		}
		out += p
	}
	return out
}
