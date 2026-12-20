package app

import (
	"context"
	"testing"
	"time"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	dpsignals "github.com/inferbraid/inferbraid/internal/dataplane/signals"
	pluginruntime "github.com/inferbraid/inferbraid/internal/plugins/runtime"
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
