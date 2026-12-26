package app

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/control/credentials"
	"github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	ctrlsync "github.com/inferbraid/inferbraid/internal/control/sync"
	"github.com/inferbraid/inferbraid/internal/dataplane/pipeline"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/auth/apikey"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/observer/accesslog"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/anthropicmessages"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/gemini"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/openaichat"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/openaiembeddings"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/openaireponses"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/rerank"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	pluginruntime "github.com/inferbraid/inferbraid/internal/plugins/runtime"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestDataPlaneRejectsInvalidExternalPoolBeforeWarmup(t *testing.T) {
	endpoint := planv1.StaticEndpoint{ID: "one", Address: "https://models.example.test", Selectable: true}
	for _, tt := range []struct {
		name   string
		change func(*planv1.Plan)
		want   string
	}{
		{"multiple", func(plan *planv1.Plan) {
			plan.Pools[0].StaticEndpoints = append(plan.Pools[0].StaticEndpoints, endpoint)
		}, "exactly one"},
		{"HTTP", func(plan *planv1.Plan) {
			plan.Pools[0].StaticEndpoints[0].Address = "http://models.example.test"
		}, "HTTPS"},
		{"dynamic", func(plan *planv1.Plan) {
			plan.Pools[0].DiscoveryBindingID = "binding"
		}, "discovery"},
		{"L2", func(plan *planv1.Plan) {
			plan.Stages = []planv1.Stage{{Category: "l2", Scope: "test/pool/external", Namespace: "test", Stage: "Filter"}}
		}, "L2"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			plan := planv1.Plan{
				Revision: "old-revision",
				Pools: []planv1.BackendPool{{
					ID: "external", Namespace: "test", Kind: "external", StaticEndpoints: []planv1.StaticEndpoint{endpoint},
				}},
			}
			tt.change(&plan)
			runtime := &dataPlaneRuntime{runner: pipeline.New()}
			for _, restoring := range []bool{false, true} {
				_, err := runtime.prepareRuntime(t.Context(), plan, noCredentialLoad, restoring)
				if err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Fatalf("warmup (restoring=%t) error = %v, want %s", restoring, err, tt.want)
				}
			}
		})
	}
}

func TestDataPlaneWarmupRejectsUnsupportedPlanCapability(t *testing.T) {
	runtime, err := newSplitDataPlane(ServeOptions{ServiceID: "instance", ReleaseGroup: "group"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runtime.client.Close)
	p := planv1.Plan{
		Revision: "invalid",
		RequiredCapabilities: []planv1.CapabilityRequirement{
			{Name: "chat.v1", Version: "2"},
		},
	}
	_, err = runtime.engine.prepareRuntime(t.Context(), p, noCredentialLoad, false)
	if err == nil || !strings.Contains(err.Error(), "chat.v1") {
		t.Fatalf("warmup error = %v, want unsupported required capability", err)
	}
}

func TestCoreModesAdvertiseTheSameWireCapabilities(t *testing.T) {
	split, err := newSplitDataPlane(ServeOptions{ServiceID: "dp", ReleaseGroup: "group"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(split.client.Close)
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "capabilities.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	hub := ctrlsync.NewHub(st, []string{"sync/v1"})
	hub.SetRevocations(revocations.NewAuthority(st))
	reg := registry.New()
	reg.MustRegister(anthropicmessages.Factory{})
	reg.MustRegister(openaireponses.Factory{})
	reg.MustRegister(rerank.Factory{})
	reg.MustRegister(gemini.Factory{})
	reg.MustRegister(openaichat.Factory{})
	reg.MustRegister(openaiembeddings.Factory{})
	reg.MustRegister(apikey.Factory{})
	reg.MustRegister(requiresChatFactory{Factory: accesslog.Factory{}})
	merged, err := newMergedRuntime(t.Context(), "group", hub, pluginruntime.NewHost(reg), pipeline.New(),
		credentials.NewMemoryBindings(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = merged.close(context.Background()) })
	want := []string{"anthropic.messages.v1@1", "chat.v1@1", "dynamic-discovery@1", "embeddings.v1@1", "gemini.v1@1", "plugin.auth@1", "rerank.v1@1", "responses.stateless.v1@1", "static-endpoints@1"}
	mergedHello, splitHello := merged.dpSession.Hello(), split.client.BeginSession().Hello()
	if !slices.Equal(mergedHello.Capabilities, want) {
		t.Fatalf("merged Hello capabilities = %v, want %v", mergedHello.Capabilities, want)
	}
	wantSplit := append(slices.Clone(want), "split-ingress@v1")
	if !slices.Equal(splitHello.Capabilities, wantSplit) {
		t.Fatalf("split Hello capabilities = %v, want %v", splitHello.Capabilities, wantSplit)
	}

	t.Run("builtin manifest can require a wired host capability", func(t *testing.T) {
		p := planv1.Plan{Revision: "supported", Stages: []planv1.Stage{{
			MountID: "events", Scope: "entry/chat", Category: "observer", Stage: plugin.StageConsumeEvents,
			PluginName: "access-log", PluginVersion: "builtin", Carrier: "builtin",
		}}}
		prepared, err := merged.engine.prepareRuntime(t.Context(), p,
			func(context.Context, planv1.Plan) (map[string]transport.Credential, error) { return nil, nil }, false)
		if err != nil {
			t.Fatalf("builtin warmup failed: %v", err)
		}
		prepared.Discard()
	})
}

type requiresChatFactory struct{ plugin.Factory }

func (f requiresChatFactory) Manifest() plugin.Manifest {
	m := f.Factory.Manifest()
	m.RequiredCapabilities = []string{"chat.v1@1"}
	return m
}

func noCredentialLoad(context.Context, planv1.Plan) (map[string]transport.Credential, error) {
	return nil, errors.New("unexpected credential load")
}
