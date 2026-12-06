package httpexec_test

import (
	"context"
	"errors"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/upstream/httpexec"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/upstream/plans"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type fakeTransport struct {
	got    plugin.ExecuteInput
	result plugin.ExecuteResult
	err    error
}

func (f *fakeTransport) Execute(_ context.Context, in plugin.ExecuteInput) (plugin.ExecuteResult, error) {
	f.got = in
	return f.result, f.err
}

func TestExecuteUsesInjectedHostTransport(t *testing.T) {
	t.Parallel()

	transport := &fakeTransport{result: plugin.ExecuteResult{
		SendEvidence: plugin.SendEvidence{State: plugin.SendStateSent},
		StatusCode:   200,
		Headers:      map[string]string{"Content-Type": "text/event-stream", "X-Test": "ok"},
	}}
	inst, err := (httpexec.Factory{Transport: transport}).Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inst.Close(context.Background()) })

	exec, ok := inst.(plugin.UpstreamExecutor)
	if !ok {
		t.Fatal("instance is not UpstreamExecutor")
	}

	input := plugin.ExecuteInput{
		PlanType: "http-single-endpoint/v1",
		TargetID: "endpoint-1",
		Body:     []byte("stream-owned-by-host"),
		Headers:  map[string]string{"Accept": "text/event-stream"},
	}
	res, err := exec.Execute(context.Background(), input)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if transport.got.TargetID != input.TargetID {
		t.Fatalf("transport target = %q, want %q", transport.got.TargetID, input.TargetID)
	}
	if res.SendEvidence.State != plugin.SendStateSent {
		t.Fatalf("send state: got %q want %q", res.SendEvidence.State, plugin.SendStateSent)
	}
	if res.StatusCode != 200 {
		t.Fatalf("status: got %d", res.StatusCode)
	}
	if res.Headers["X-Test"] != "ok" {
		t.Fatalf("header X-Test: got %q", res.Headers["X-Test"])
	}
	if res.Headers["Content-Type"] != "text/event-stream" {
		t.Fatalf("SSE content type lost: %q", res.Headers["Content-Type"])
	}
	if res.SendEvidence.LastStep != "single" {
		t.Fatalf("last step = %q", res.SendEvidence.LastStep)
	}
}

func TestExecuteRequiresTarget(t *testing.T) {
	t.Parallel()

	inst, err := (httpexec.Factory{Transport: &fakeTransport{}}).Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	exec := inst.(plugin.UpstreamExecutor)
	_, err = exec.Execute(context.Background(), plugin.ExecuteInput{})
	if err == nil {
		t.Fatal("expected error for empty target")
	}
}

func TestExecuteRejectsPDPlanType(t *testing.T) {
	t.Parallel()

	inst, err := (httpexec.Factory{Transport: &fakeTransport{}}).Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = inst.(plugin.UpstreamExecutor).Execute(context.Background(), plugin.ExecuteInput{
		PlanType: plans.PlanPrefillDecodeV1,
		TargetID: "endpoint-1",
	})
	if err == nil {
		t.Fatal("expected unsupported plan type")
	}
}

func TestCreateRequiresHostTransport(t *testing.T) {
	t.Parallel()

	_, err := (httpexec.Factory{}).Create(context.Background(), nil)
	if err == nil {
		t.Fatal("expected missing host transport error")
	}
	var pluginErr *plugin.Error
	if !errors.As(err, &pluginErr) || pluginErr.Kind != plugin.KindUnavailable {
		t.Fatalf("error = %#v, want unavailable", err)
	}
}

func TestValidatePlanType(t *testing.T) {
	t.Parallel()
	if err := httpexec.ValidatePlanType(""); err != nil {
		t.Fatal(err)
	}
	if err := httpexec.ValidatePlanType(httpexec.SupportedPlanType); err != nil {
		t.Fatal(err)
	}
	if err := httpexec.ValidatePlanType("unknown/v1"); err == nil {
		t.Fatal("expected rejection")
	}
}
