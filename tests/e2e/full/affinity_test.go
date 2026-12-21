package full_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

func TestSessionAffinityGateway(t *testing.T) {
	p := startFullProcess(t, tempStore(t))
	defer p.stop(t)
	client := &http.Client{Timeout: 5 * time.Second}
	mocks := []*mockopenai.Server{mockopenai.New(), mockopenai.New()}
	endpoints := make([]adminv1.Endpoint, 0, len(mocks))
	for idx, mock := range mocks {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-InferBraid-Session") != "" {
				t.Error("session hint forwarded")
			}
			mock.Handler().ServeHTTP(w, r)
		}))
		t.Cleanup(server.Close)
		endpoints = append(endpoints, adminv1.Endpoint{ID: fmt.Sprintf("ep-%d", idx), Generation: "one", Selectable: true, Address: server.URL})
	}
	set := putFullDeclarations(t, client, p.admin, endpoints[0].Address, endpoints[1].Address, "self_hosted")
	set.poolA = putDeclaration(t, client, p.admin+"/admin/v1/namespaces/default/pools/pool-a", set.poolA, adminv1.BackendPoolSpec{
		Kind: "self_hosted", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"}, UpstreamModel: "mock-a", UpstreamAuth: "none", Capabilities: map[string]string{"operation": "openai.chat", "streaming": "true"}, StaticEndpoints: endpoints,
		L2Pipeline: adminv1.StagePipeline{Score: []adminv1.PluginMount{{Active: "session-sticky@builtin", Config: json.RawMessage(`{"sessionHeader":"X-InferBraid-Session"}`)}}},
	})
	release := publishPlan(t, client, p.admin, "session", "", set)
	waitAdmitted(t, client, p.admin, release.CandidateRevision)
	send := func(hint string) int64 {
		t.Helper()
		before := mocks[1].ChatRequests.Load()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, p.dataURL+"/v1/chat/completions", strings.NewReader(`{"model":"mock-gpt","messages":[{"role":"user","content":"ok"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = fullHost
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+fullAPIKey)
		req.Header.Set("X-InferBraid-Session", hint)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("status %d", resp.StatusCode)
		}
		return mocks[1].ChatRequests.Load() - before
	}
	for n := range 12 {
		key := fmt.Sprintf("s%d", n)
		first := send(key)
		if first != send(key) {
			t.Fatal("session switched endpoints")
		}
	}
	if mocks[0].ChatRequests.Load() == 0 || mocks[1].ChatRequests.Load() == 0 {
		t.Fatal("session score ignored")
	}
	send("")
	if mocks[0].ChatRequests.Load()+mocks[1].ChatRequests.Load() != 25 {
		t.Fatal("unexpected request count")
	}
}
