package full_test

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

func TestFailoverUsesPluginTargetOnlyWhenSendIsSafe(t *testing.T) {
	other, chosen := mockopenai.New(), mockopenai.New()
	otherURL, chosenURL := startMock(t, other), startMock(t, chosen)
	var listen net.ListenConfig
	closed, err := listen.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	unreachable := "http://" + closed.Addr().String()
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}

	var received atomic.Int32
	uncertain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		received.Add(1)
		conn, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	t.Cleanup(uncertain.Close)

	process := startFullProcess(t, tempStore(t))
	t.Cleanup(func() { process.stop(t) })
	client := &http.Client{Timeout: 5 * time.Second}
	set := putFullDeclarations(t, client, process.admin, unreachable, otherURL, "self_hosted")
	const ns = "/admin/v1/namespaces/default"
	choosePool := func(address string) adminv1.BackendPoolSpec {
		return adminv1.BackendPoolSpec{
			Kind: "self_hosted", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"}, UpstreamAuth: "none",
			Capabilities:    map[string]string{"operation": "openai.chat", "streaming": "true"},
			StaticEndpoints: []adminv1.Endpoint{{ID: "one", Generation: "1", Address: address, Selectable: true}},
		}
	}
	chosenRev := putDeclaration(t, client, process.admin+ns+"/pools/pool-c", "", choosePool(chosenURL))
	set.route = putDeclaration(t, client, process.admin+ns+"/entries/chat/routes/mock-gpt", set.route, adminv1.ModelRouteSpec{
		Model: "mock-gpt", OperationID: "openai.chat",
		Targets: []adminv1.RouteTarget{{Pool: "pool-a", Weight: 100}, {Pool: "pool-b", Weight: 0}, {Pool: "pool-c", Weight: 0}},
		L1Pipeline: adminv1.StagePipeline{Failover: []adminv1.PluginMount{{
			Active: "failover@builtin",
			Config: json.RawMessage(`{"order":["pool-a","pool-c","pool-b"],"maxAttempts":2,"retryOn":["*"]}`),
		}}},
	})
	publish := func(id, base string) string {
		t.Helper()
		resp := adminRequest(t, client, http.MethodPost, process.admin+"/admin/v1/releases", "", adminv1.ReleaseRequest{
			RequestID: id, ReleaseGroup: fullGroup, BaseRevision: base,
			Selections: append(selections(set), adminv1.ResourceSelection{
				Kind: "BackendPool", Namespace: "default", Name: "pool-c", Revision: chosenRev,
			}),
		})
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusAccepted {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("publish failover: %s %s", resp.Status, body)
		}
		var release adminv1.Release
		if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
			t.Fatal(err)
		}
		waitAdmitted(t, client, process.admin, release.CandidateRevision)
		return release.CandidateRevision
	}

	base := publish("failover-not-sent", "")
	resp := chat(t, client, process.dataURL)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || chosen.ChatRequests.Load() != 1 || other.ChatRequests.Load() != 0 {
		t.Fatalf("failover result: %s %s (chosen=%d, other=%d)", resp.Status, body,
			chosen.ChatRequests.Load(), other.ChatRequests.Load())
	}

	set.poolA = putDeclaration(t, client, process.admin+ns+"/pools/pool-a", set.poolA, choosePool(uncertain.URL))
	publish("failover-send-unknown", base)
	resp = chat(t, client, process.dataURL)
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusOK || received.Load() != 1 ||
		chosen.ChatRequests.Load() != 1 || other.ChatRequests.Load() != 0 {
		t.Fatalf("uncertain send replayed: %s (primary=%d, chosen=%d, other=%d)", resp.Status,
			received.Load(), chosen.ChatRequests.Load(), other.ChatRequests.Load())
	}
}
