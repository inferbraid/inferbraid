package plan_test

import (
	"encoding/json"
	"sync"
	"testing"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/plan"
)

func TestHolderLoadStoreClear(t *testing.T) {
	t.Parallel()
	var h plan.Holder
	if _, ok := h.Load(); ok {
		t.Fatal("expected empty holder")
	}
	p := planv1.Plan{Revision: "r1", Digest: "d1"}
	h.Store(p)
	got, ok := h.Load()
	if !ok || got.Revision != "r1" || got.Digest != "d1" {
		t.Fatalf("load = %+v ok=%v", got, ok)
	}
	h.Clear()
	if _, ok := h.Load(); ok {
		t.Fatal("expected cleared holder")
	}
}

func TestHolderCompareAndSwap(t *testing.T) {
	t.Parallel()
	var h plan.Holder
	if !h.CompareAndSwap("", "", planv1.Plan{Revision: "r1", Digest: "d1"}) {
		t.Fatal("expected CAS on empty")
	}
	if h.CompareAndSwap("", "", planv1.Plan{Revision: "r2", Digest: "d2"}) {
		t.Fatal("expected CAS fail on non-empty with empty expect")
	}
	if !h.CompareAndSwap("r1", "d1", planv1.Plan{Revision: "r2", Digest: "d2"}) {
		t.Fatal("expected CAS success")
	}
	got, _ := h.Load()
	if got.Revision != "r2" {
		t.Fatalf("revision = %q", got.Revision)
	}
	if h.CompareAndSwap("r1", "d1", planv1.Plan{Revision: "r3", Digest: "d3"}) {
		t.Fatal("expected stale CAS to fail")
	}
}

func TestHolderProtectsNestedPlanDataFromAliasing(t *testing.T) {
	t.Parallel()
	var h plan.Holder
	original := planv1.Plan{
		Revision: "r1",
		Digest:   "d1",
		AuthorizedRoutes: []planv1.AuthorizedRoute{{
			PoolTargets:          []planv1.PoolTarget{{PoolID: "pool-1"}},
			RequiredCapabilities: []string{"chat.v1"},
		}},
		Pools: []planv1.BackendPool{{
			ID:           "pool-1",
			Capabilities: map[string]string{"protocol": "chat"},
			StaticEndpoints: []planv1.StaticEndpoint{{
				ID:           "endpoint-1",
				Capabilities: map[string]string{"zone": "a"},
			}},
		}},
		Stages: []planv1.Stage{{
			MountID:      "stage-1",
			Config:       json.RawMessage(`{"mode":"strict"}`),
			ConfigJSON:   []byte(`{"legacy":true}`),
			AllowedPools: []string{"pool-1"},
		}},
		Capabilities: []string{"chat.v1"},
		Bindings:     map[string]string{"pool-1": "binding-1"},
	}
	h.Store(original)

	original.AuthorizedRoutes[0].PoolTargets[0].PoolID = "mutated"
	original.Pools[0].Capabilities["protocol"] = "mutated"
	original.Pools[0].StaticEndpoints[0].Capabilities["zone"] = "mutated"
	original.Stages[0].Config[0] = 'x'
	original.Stages[0].AllowedPools[0] = "mutated"
	original.Capabilities[0] = "mutated"
	original.Bindings["pool-1"] = "mutated"

	first, ok := h.Load()
	if !ok {
		t.Fatal("expected stored plan")
	}
	if first.AuthorizedRoutes[0].PoolTargets[0].PoolID != "pool-1" ||
		first.Pools[0].Capabilities["protocol"] != "chat" ||
		first.Pools[0].StaticEndpoints[0].Capabilities["zone"] != "a" ||
		string(first.Stages[0].Config) != `{"mode":"strict"}` ||
		first.Stages[0].AllowedPools[0] != "pool-1" ||
		first.Capabilities[0] != "chat.v1" ||
		first.Bindings["pool-1"] != "binding-1" {
		t.Fatalf("stored plan was aliased: %+v", first)
	}

	first.Pools[0].Capabilities["protocol"] = "load-mutated"
	first.AuthorizedRoutes[0].PoolTargets[0].PoolID = "load-mutated"
	second, _ := h.Load()
	if second.Pools[0].Capabilities["protocol"] != "chat" ||
		second.AuthorizedRoutes[0].PoolTargets[0].PoolID != "pool-1" {
		t.Fatalf("loaded plan exposed holder storage: %+v", second)
	}
}

func TestPinnedPlanSurvivesSwitchAndReclaimsAfterLastReference(t *testing.T) {
	t.Parallel()
	var h plan.Holder
	var (
		mu        sync.Mutex
		reclaimed []plan.Identity
	)
	h.AddReclaimHook(func(id plan.Identity) {
		mu.Lock()
		defer mu.Unlock()
		reclaimed = append(reclaimed, id)
	})
	h.Store(planv1.Plan{
		ReleaseGroup:      "group-1",
		Revision:          "r1",
		Digest:            "d1",
		DiscoveryBindings: []planv1.DiscoveryBinding{{PoolUID: "pool-uid-1", BindingID: "binding-1"}},
		PluginVersions:    []planv1.PinnedPluginVersion{{Name: "auth", Version: "v1"}},
	})
	first, ok := h.PinForRequest()
	if !ok {
		t.Fatal("expected request pin")
	}
	second, ok := h.PinForRequest()
	if !ok {
		t.Fatal("expected second request pin")
	}

	h.Store(planv1.Plan{ReleaseGroup: "group-1", Revision: "r2", Digest: "d2"})
	if got := first.Plan(); got.Revision != "r1" {
		t.Fatalf("old request revision = %q, want r1", got.Revision)
	}
	current, ok := h.PinForRequest()
	if !ok {
		t.Fatal("expected current request pin")
	}
	if got := current.Plan(); got.Revision != "r2" {
		t.Fatalf("new request revision = %q, want r2", got.Revision)
	}
	bindings := first.DiscoveryBindings()
	plugins := first.PluginVersions()
	if len(bindings) != 1 || bindings[0].BindingID != "binding-1" {
		t.Fatalf("pinned bindings = %+v", bindings)
	}
	if len(plugins) != 1 || plugins[0].Version != "v1" {
		t.Fatalf("pinned plugins = %+v", plugins)
	}

	first.Release()
	first.Release()
	mu.Lock()
	if len(reclaimed) != 0 {
		t.Fatalf("reclaimed before last reference: %+v", reclaimed)
	}
	mu.Unlock()

	second.Release()
	mu.Lock()
	if len(reclaimed) != 1 || reclaimed[0].Revision != "r1" {
		t.Fatalf("reclaimed = %+v, want r1 exactly once", reclaimed)
	}
	mu.Unlock()
	current.Release()
}

func TestRetainRuntimeConcurrentWithReleaseAndClear(t *testing.T) {
	t.Parallel()
	for range 64 {
		var holder plan.Holder
		reclaimed := make(chan struct{})
		holder.StoreRuntime(planv1.Plan{Revision: "r1"}, nil, func() { close(reclaimed) })
		pinned, ok := holder.PinForRequest()
		if !ok {
			t.Fatal("expected request pin")
		}

		start := make(chan struct{})
		var release func()
		var wg sync.WaitGroup
		wg.Go(func() {
			<-start
			release = pinned.RetainRuntime()
		})
		wg.Go(func() {
			<-start
			pinned.Release()
		})
		wg.Go(func() {
			<-start
			holder.Clear()
		})
		close(start)
		wg.Wait()

		if got := holder.ActivePins(); got != 0 {
			t.Errorf("active request pins after release = %d", got)
		}
		if release != nil {
			select {
			case <-reclaimed:
				t.Error("runtime reclaimed before background reference was released")
			default:
			}
			release()
			release()
		}
		select {
		case <-reclaimed:
		default:
			t.Fatal("retired runtime not reclaimed after its last reference")
		}
		if pinned.RetainRuntime() != nil {
			t.Fatal("released plan was retained")
		}
	}
}
