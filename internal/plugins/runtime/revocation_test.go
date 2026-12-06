package runtime_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	pluginruntime "github.com/inferbraid/inferbraid/internal/plugins/runtime"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestRevocationGatesAsyncCallbacksButAllowsLeaseLifecycle(t *testing.T) {
	instance := &revocationPlugin{}
	reg := registry.New()
	for _, spec := range []struct {
		name     string
		category plugin.Category
		stage    string
	}{
		{"admission", plugin.CategoryL1, plugin.StageRequestAdmit},
		{"observer", plugin.CategoryObserver, plugin.StageConsumeEvents},
		{"signals", plugin.CategoryMetricsCollector, plugin.StageCollectSignals},
	} {
		reg.MustRegister(authFactory{
			manifest: plugin.Manifest{
				Name: spec.name, Version: "builtin", Runtime: plugin.RuntimeBuiltin,
				Category: spec.category, Stages: []string{spec.stage},
			},
			create: func() plugin.Instance { return instance },
		})
	}
	gate := &softGate{}
	host := pluginruntime.NewHost(reg)
	t.Cleanup(func() { _ = host.Close(context.Background()) })
	mounts := []pluginruntime.MountSpec{
		{ID: "admit", PluginKey: "admission@builtin", VersionID: "team/admission@v2", Stage: plugin.StageRequestAdmit},
		{ID: "observe", PluginKey: "observer@builtin", VersionID: "team/observer@v2", Stage: plugin.StageConsumeEvents},
		{ID: "signals", PluginKey: "signals@builtin", VersionID: "team/signals@v2", Stage: plugin.StageCollectSignals},
	}
	prepared, err := host.Prepare(t.Context(), pluginruntime.Plan{Revision: "first", Mounts: mounts, PluginUse: gate})
	if err != nil {
		t.Fatal(err)
	}
	if err := host.Activate(prepared); err != nil {
		t.Fatal(err)
	}
	pin := func(id string) *pluginruntime.Ref {
		t.Helper()
		ref, err := host.Pin(id)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(ref.Release)
		return ref
	}
	admit, observe, signals := pin("admit"), pin("observe"), pin("signals")
	call := plugin.CallContext{}
	granted, err := admit.RequestAdmit(t.Context(), call, plugin.RequestAdmitInput{})
	if err != nil || granted.Lease == nil {
		t.Fatalf("initial admission: %+v %v", granted, err)
	}
	gate.revoked.Store(true)
	if _, err := host.Prepare(t.Context(), pluginruntime.Plan{Revision: "new", Mounts: mounts, PluginUse: gate}); !errors.Is(err, errSoftRevoked) {
		t.Fatalf("candidate warmup error = %v", err)
	}
	if _, err := admit.RequestAdmit(t.Context(), call, plugin.RequestAdmitInput{}); !errors.Is(err, errSoftRevoked) {
		t.Fatalf("new admission error = %v", err)
	}
	if _, err := observe.ConsumeEvents(t.Context(), call, plugin.EventBatch{}); !errors.Is(err, errSoftRevoked) {
		t.Fatalf("observer error = %v", err)
	}
	if _, err := signals.CollectSignals(t.Context(), call, plugin.CollectSignalsInput{}); !errors.Is(err, errSoftRevoked) {
		t.Fatalf("collector error = %v", err)
	}
	if instance.calls.Load() != 1 {
		t.Fatalf("unexpected new callbacks: %d", instance.calls.Load())
	}
	if _, err := admit.RenewLease(t.Context(), call, *granted.Lease, "renew"); err != nil {
		t.Fatal(err)
	}
	if err := admit.OnFinish(t.Context(), call, *granted.Lease, plugin.FinishReasonCompleted); err != nil {
		t.Fatal(err)
	}
	if err := admit.ReleaseLease(t.Context(), call, *granted.Lease, "release"); err != nil {
		t.Fatal(err)
	}
	if instance.cleanup.Load() != 3 {
		t.Fatalf("lease lifecycle callbacks = %d, want 3", instance.cleanup.Load())
	}
}

var errSoftRevoked = errors.New("test plugin version revoked")

type softGate struct{ revoked atomic.Bool }

func (g *softGate) CheckPlugin(string) error {
	if g.revoked.Load() {
		return errSoftRevoked
	}
	return nil
}

func (*softGate) TrackPlugin(string, context.CancelCauseFunc) func() { return func() {} }

type revocationPlugin struct {
	calls   atomic.Int32
	cleanup atomic.Int32
}

func (*revocationPlugin) Close(context.Context) error { return nil }
func (p *revocationPlugin) RequestAdmit(context.Context, plugin.RequestAdmitInput) (plugin.AdmitResult, error) {
	p.calls.Add(1)
	return plugin.AdmitResult{Lease: &plugin.Lease{ID: "existing", Scope: plugin.LeaseScopeRequest}}, nil
}
func (p *revocationPlugin) ConsumeEvents(context.Context, plugin.EventBatch) (plugin.EventAck, error) {
	p.calls.Add(1)
	return plugin.EventAck{}, nil
}
func (p *revocationPlugin) CollectSignals(context.Context, plugin.CollectSignalsInput) (plugin.SignalBatch, error) {
	p.calls.Add(1)
	return plugin.SignalBatch{}, nil
}
func (p *revocationPlugin) RenewLease(_ context.Context, lease plugin.Lease, _ string) (plugin.Lease, error) {
	p.cleanup.Add(1)
	return lease, nil
}
func (p *revocationPlugin) OnFinish(context.Context, plugin.Lease, plugin.FinishReason) error {
	p.cleanup.Add(1)
	return nil
}
func (p *revocationPlugin) ReleaseLease(context.Context, plugin.Lease, string) error {
	p.cleanup.Add(1)
	return nil
}
