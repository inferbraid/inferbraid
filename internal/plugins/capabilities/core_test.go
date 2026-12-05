package capabilities_test

import (
	"slices"
	"testing"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/plugins/capabilities"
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
	} {
		got := capabilities.MatchToken(tt.token, planv1.CapabilityRequirement{Name: "chat.v1", Version: tt.version})
		if got != tt.want {
			t.Errorf("match(%s, version=%q) = %t, want %t", tt.token, tt.version, got, tt.want)
		}
	}
}
