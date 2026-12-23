package capabilities_test

import (
	"slices"
	"testing"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/auth/jwt"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/jsonpassthrough"
	"github.com/inferbraid/inferbraid/internal/plugins/capabilities"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestCoreCapabilitiesRequireWiredImplementations(t *testing.T) {
	core := capabilities.NewCore([]plugin.Manifest{
		{Name: "openai-chat", Version: "builtin", Category: plugin.CategoryProtocol, Runtime: plugin.RuntimeBuiltin,
			Capabilities: []string{"chat.v1"}, Stages: []string{plugin.StageDecode, plugin.StageEncodeUpstream}},
		{Name: "openai-responses", Version: "builtin", Category: plugin.CategoryProtocol, Runtime: plugin.RuntimeBuiltin,
			Capabilities: []string{"responses.v1"}, Stages: []string{plugin.StageDecode, plugin.StageEncodeUpstream}},
		{Name: "api-key", Version: "v1", Category: plugin.CategoryAuth, Runtime: plugin.RuntimeGRPC,
			Stages: []string{plugin.StageAuthenticate}},
	}, false)
	if got, want := core.Hello(), []string{"chat.v1@1", "static-endpoints@1"}; !slices.Equal(got, want) {
		t.Fatalf("Hello capabilities = %v, want %v", got, want)
	}
	if err := core.CheckPlan([]planv1.CapabilityRequirement{{Name: "chat.v1"}}); err != nil {
		t.Fatal(err)
	}
	if err := core.CheckPlan([]planv1.CapabilityRequirement{{Name: "chat.v1", Version: "2"}}); err == nil {
		t.Fatal("mismatched capability version accepted")
	}
	plan := core.Plan()
	plan["responses.v1"] = "1"
	if err := core.CheckPlan([]planv1.CapabilityRequirement{{Name: "responses.v1"}}); err == nil {
		t.Fatal("mutating a copy changed the live capability inventory")
	}
}

func TestCoreCapabilitiesComeFromWiredStagesNotPluginNames(t *testing.T) {
	tests := []struct {
		name     string
		manifest plugin.Manifest
		want     []string
	}{
		{
			name: "chat request path",
			manifest: plugin.Manifest{
				Name: "test-chat-adapter", Version: "builtin", Category: plugin.CategoryProtocol, Runtime: plugin.RuntimeBuiltin,
				Stages: []string{plugin.StageDecode, plugin.StageEncodeUpstream}, Capabilities: []string{capabilities.Chat},
			},
			want: []string{"chat.v1@1", "static-endpoints@1"},
		},
		{
			name: "chat adapter lacking the upstream path",
			manifest: plugin.Manifest{
				Name: "openai-chat", Version: "builtin", Category: plugin.CategoryProtocol, Runtime: plugin.RuntimeBuiltin,
				Stages: []string{plugin.StageDecode}, Capabilities: []string{capabilities.Chat},
			},
			want: []string{"static-endpoints@1"},
		},
		{
			name: "primary authenticator",
			manifest: plugin.Manifest{
				Name: "test-authenticator", Version: "builtin", Category: plugin.CategoryAuth, Runtime: plugin.RuntimeBuiltin,
				Stages: []string{plugin.StageAuthenticate},
			},
			want: []string{"plugin.auth@1", "static-endpoints@1"},
		},
		{
			name: "unwired auth stage",
			manifest: plugin.Manifest{
				Name: "api-key", Version: "builtin", Category: plugin.CategoryAuth, Runtime: plugin.RuntimeBuiltin,
				Stages: []string{plugin.StageVerify, plugin.StageEnrich},
			},
			want: []string{"static-endpoints@1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := capabilities.NewCore([]plugin.Manifest{tt.manifest}, false).Hello()
			if !slices.Equal(got, tt.want) {
				t.Fatalf("Hello capabilities = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCoreCapabilityInventorySkipsRegisteredOnlyFactories(t *testing.T) {
	reg := registry.New()
	reg.MustRegister(jwt.Factory{})
	reg.MustRegister(jsonpassthrough.Factory{})
	if got, want := capabilities.NewCore(builtin.CoreCapabilityManifests(reg.List()), false).Hello(),
		[]string{"static-endpoints@1"}; !slices.Equal(got, want) {
		t.Fatalf("factory-only registrations advertised capabilities: %v, want %v", got, want)
	}

	all := registry.New()
	if err := builtin.RegisterAll(all); err != nil {
		t.Fatal(err)
	}
	if got, want := capabilities.NewCore(builtin.CoreCapabilityManifests(all.List()), true).Hello(),
		[]string{"anthropic.messages.v1@1", "chat.v1@1", "dynamic-discovery@1", "embeddings.v1@1", "gemini.v1@1", "plugin.auth@1", "rerank.v1@1", "responses.stateless.v1@1", "static-endpoints@1"}; !slices.Equal(got, want) {
		t.Fatalf("wired inventory = %v, want %v", got, want)
	}
}

func TestHelloCapabilityMatchesLegacyAndVersionedRequirements(t *testing.T) {
	for _, tt := range []struct {
		token   string
		version string
		want    bool
	}{
		{"chat.v1", "", true},
		{"chat.v1@1", "", true},
		{"chat.v1@1", "1", true},
		{"chat.v1", "1", false},
		{"chat.v1@2", "1", false},
		{"not-chat.v1@1", "1", false},
		{"chat.v1@", "", false},
		{"chat.v1@1@2", "", false},
		{"chat.v1@*", "", false},
		{"chat.v1@ 1", "", false},
		{" chat.v1@1", "1", false},
	} {
		got := capabilities.MatchToken(tt.token, planv1.CapabilityRequirement{Name: "chat.v1", Version: tt.version})
		if got != tt.want {
			t.Errorf("match(%s, version=%q) = %t, want %t", tt.token, tt.version, got, tt.want)
		}
	}
}
