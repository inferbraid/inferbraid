package app

import (
	"context"
	"strconv"
	"testing"
	"time"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	dpsignals "github.com/inferbraid/inferbraid/internal/dataplane/signals"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/metrics/vllm"
	pluginruntime "github.com/inferbraid/inferbraid/internal/plugins/runtime"
	"github.com/inferbraid/inferbraid/internal/testutil"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestRuntimeMountSpecCarriesStageGovernance(t *testing.T) {
	stage := planv1.Stage{
		MountID: "score", Category: string(plugin.CategoryL2), Stage: plugin.StageScore,
		PluginName: "prefix-cache", PluginVersion: "builtin-v1", Carrier: "builtin",
		Optional: true, FailurePolicy: string(plugin.FailurePolicySkip), TimeoutMillis: 25,
	}
	spec := runtimeMountSpec(stage)
	if spec.Required || spec.Fallback != pluginruntime.FallbackSkip ||
		spec.Governance.FailurePolicy != plugin.FailurePolicySkip ||
		spec.Governance.TimeoutMillis != 25 {
		t.Fatalf("runtime mount spec = %#v", spec)
	}
}

func TestNewPlanSignalSchedulersWritesSharedStore(t *testing.T) {
	store := dpsignals.NewStore(nil)
	collector := &recordingSignalCollector{}
	plan := planv1.Plan{
		Pools: []planv1.BackendPool{{
			ID: "pool-a",
			StaticEndpoints: []planv1.StaticEndpoint{{
				ID: "endpoint-a", Generation: "gen-a", Selectable: true,
				Capabilities: map[string]string{"metrics_url": "http://192.0.2.10:8000/metrics"},
			}},
		}},
		Stages: []planv1.Stage{{
			MountID: "metrics-a", Scope: "pool/pool-a",
			Category: string(plugin.CategoryMetricsCollector), Stage: plugin.StageCollectSignals,
		}},
	}

	schedulers, err := newPlanSignalSchedulers(plan, map[string]*dpsignals.Store{"pool/pool-a": store}, map[string]dpsignals.Collector{
		"metrics-a": collector,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(schedulers) != 1 {
		t.Fatalf("schedulers = %d, want 1", len(schedulers))
	}
	if _, err := schedulers[0].CollectOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if collector.poolID != "pool-a" || len(collector.endpoints) != 1 ||
		collector.endpoints[0].ID != "endpoint-a" ||
		collector.endpoints[0].Attrs["metrics_url"] == "" {
		t.Fatalf("collector input = pool %q, endpoints %#v", collector.poolID, collector.endpoints)
	}
	if _, ok := store.Fresh("endpoint-a", "gen-a", "load", "test"); !ok {
		t.Fatal("collector output was not written to the data-plane signal store")
	}
}

type recordingSignalCollector struct {
	poolID    string
	endpoints []plugin.Candidate
}

func (c *recordingSignalCollector) CollectSignals(
	_ context.Context,
	_ plugin.CallContext,
	in plugin.CollectSignalsInput,
) (plugin.SignalBatch, error) {
	c.poolID = in.PoolID
	c.endpoints = append([]plugin.Candidate(nil), in.Endpoints...)
	now := time.Now()
	return plugin.SignalBatch{Signals: []plugin.Signal{{
		EndpointID: "endpoint-a", Generation: "gen-a", Name: "load",
		Value: 0.25, Source: "test", SampledAt: now, ExpiresAt: now.Add(time.Minute),
	}}}, nil
}

type engineCollector struct{ plugin.MetricsCollector }

func (c engineCollector) CollectSignals(ctx context.Context, _ plugin.CallContext, in plugin.CollectSignalsInput) (plugin.SignalBatch, error) {
	for i := range in.Endpoints {
		in.Endpoints[i].Attrs["metrics_text"] = "vllm:num_requests_waiting 2"
	}
	return c.MetricsCollector.CollectSignals(ctx, in)
}

func TestEngineFullRound(t *testing.T) {
	clock := testutil.NewVirtualClock(time.Unix(100, 0))
	inst, err := (vllm.Factory{Clock: clock}).Create(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	store := dpsignals.NewStore(clock)
	plan := planv1.Plan{Pools: []planv1.BackendPool{{ID: "p"}}, Stages: []planv1.Stage{{MountID: "m", Scope: "pool/p", PluginName: "vllm", Category: string(plugin.CategoryMetricsCollector), Stage: plugin.StageCollectSignals}}}
	add := func(id string) {
		plan.Pools[0].StaticEndpoints = append(plan.Pools[0].StaticEndpoints, planv1.StaticEndpoint{ID: id, Generation: "1", Selectable: true, Address: "http://example.invalid"})
	}
	for i := range 512 {
		add(strconv.Itoa(i))
	}
	build := func() ([]*dpsignals.Scheduler, error) {
		return newPlanSignalSchedulers(plan, map[string]*dpsignals.Store{"pool/p": store}, map[string]dpsignals.Collector{"m": engineCollector{inst.(plugin.MetricsCollector)}})
	}
	schedulers, err := build()
	if err != nil {
		t.Fatal(err)
	}
	for range 4 {
		if _, err := schedulers[0].CollectOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		for i := range 512 {
			sig, ok := store.Fresh(strconv.Itoa(i), "1", dpsignals.SignalLoadWaitingRequests, dpsignals.SourceVLLMProm)
			if !ok || !sig.SampledAt.Equal(clock.Now()) {
				t.Fatalf("endpoint %d stale", i)
			}
		}
		clock.Advance(5 * time.Second)
	}
	add("extra")
	if _, err := build(); err == nil {
		t.Fatal("accepted oversized engine pool")
	}
}
