package full_test

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

func TestBuiltinPlanCapabilityCompilesAndActivates(t *testing.T) {
	first, other := mockopenai.New(), mockopenai.New()
	firstURL, otherURL := startMock(t, first), startMock(t, other)
	process := startFullProcess(t, tempStore(t))
	t.Cleanup(func() { process.stop(t) })
	client := &http.Client{Timeout: 5 * time.Second}
	set := putFullDeclarations(t, client, process.admin, firstURL, otherURL, "self_hosted")

	const ns = "/admin/v1/namespaces/default"
	pluginRevision := putDeclaration(t, client, process.admin+ns+"/plugins/least-request/versions/v1", "", adminv1.PluginVersionSpec{
		Category: "l2", Carrier: "builtin", Stages: []string{"Score"},
		// The static pool would not otherwise require discovery. The
		// declaration names a Core fact, without changing plugin permissions.
		RequiredCapabilities: []string{"dynamic-discovery"},
	})
	set.poolA = putDeclaration(t, client, process.admin+ns+"/pools/pool-a", set.poolA, adminv1.BackendPoolSpec{
		Kind: "self_hosted", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"}, UpstreamAuth: "none",
		Capabilities: map[string]string{"operation": "openai.chat", "streaming": "true"},
		StaticEndpoints: []adminv1.Endpoint{{
			ID: "one", Generation: "1", Address: firstURL, Selectable: true,
			Capabilities: map[string]string{"waiting_requests": "0"},
		}},
		L2Pipeline: adminv1.StagePipeline{Score: []adminv1.PluginMount{{Active: "least-request@v1"}}},
	})
	selected := append(selections(set), adminv1.ResourceSelection{
		Kind: "PluginVersion", Namespace: "default", Name: "least-request@v1", Revision: pluginRevision,
	})
	preview := adminRequest(t, client, http.MethodPost, process.admin+"/admin/v1/releases/preview", "",
		adminv1.PreviewRequest{ReleaseGroup: fullGroup, Selections: selected})
	defer preview.Body.Close()
	if preview.StatusCode != http.StatusOK {
		t.Fatalf("preview = %s", preview.Status)
	}
	var result adminv1.PreviewResponse
	if err := json.NewDecoder(preview.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(result.Plan.RequiredCapabilities, planv1.CapabilityRequirement{Name: "dynamic-discovery", Version: "1"}) {
		t.Fatalf("preview did not pin the live capability version: %+v", result.Plan.RequiredCapabilities)
	}

	published := adminRequest(t, client, http.MethodPost, process.admin+"/admin/v1/releases", "",
		adminv1.ReleaseRequest{RequestID: "builtin-capability", ReleaseGroup: fullGroup, Selections: selected})
	defer published.Body.Close()
	if published.StatusCode != http.StatusAccepted {
		t.Fatalf("publish = %s", published.Status)
	}
	waitAdmitted(t, client, process.admin, result.Plan.Revision)
	response := chat(t, client, process.dataURL)
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || first.ChatRequests.Load() != 1 || other.ChatRequests.Load() != 0 {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("inference status=%s first=%d other=%d: %s", response.Status, first.ChatRequests.Load(), other.ChatRequests.Load(), body)
	}
}
