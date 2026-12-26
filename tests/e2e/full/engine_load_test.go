package full_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/app"
	"github.com/inferbraid/inferbraid/internal/dataplane/attribution"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

func TestEngineLoadGateway(t *testing.T) {
	for engine, metric := range map[string]string{"vllm": "vllm:num_requests_waiting", "sglang": "sglang:num_queue_requests"} {
		t.Run(engine, func(t *testing.T) {
			var scrapes, idle atomic.Int32
			idle.Store(1)
			mocks := []*mockopenai.Server{mockopenai.New(), mockopenai.New()}
			endpoints := make([]adminv1.Endpoint, 0, len(mocks))
			for index, mock := range mocks {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/metrics" {
						if r.Header.Get("Authorization") != "" {
							t.Error("unexpected scrape credentials")
						}
						load := 9
						if int(idle.Load()) == index {
							load = 0
						}
						_, _ = fmt.Fprintf(w, "%s %d\n", metric, load)
						scrapes.Add(1)
						return
					}
					mock.Handler().ServeHTTP(w, r)
				}))
				t.Cleanup(server.Close)
				endpoints = append(endpoints, adminv1.Endpoint{ID: fmt.Sprintf("ep-%d", index), Generation: "one", Selectable: true, Address: server.URL, Capabilities: map[string]string{"metrics_text": metric + " 1", "metrics_url": "http://ignored.invalid/metrics"}})
			}
			facts := attribution.New(512)
			p := startFullProcess(t, tempStore(t), func(opt *app.ServeOptions) { opt.Attribution = facts })
			defer p.stop(t)
			client := &http.Client{Timeout: 5 * time.Second}
			set := putFullDeclarations(t, client, p.admin, endpoints[0].Address, endpoints[1].Address, "self_hosted")
			set.poolA = putDeclaration(t, client, p.admin+"/admin/v1/namespaces/default/pools/pool-a", set.poolA, adminv1.BackendPoolSpec{
				Kind: "self_hosted", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"}, UpstreamModel: "mock-a", UpstreamAuth: "none", Capabilities: map[string]string{"operation": "openai.chat", "streaming": "true"}, StaticEndpoints: endpoints,
				MetricsCollectors: []adminv1.PluginMount{{Active: engine + "@builtin"}},
				L2Pipeline:        adminv1.StagePipeline{Score: []adminv1.PluginMount{{Active: "engine-load@builtin", Config: json.RawMessage(`{"metric":"queue"}`)}}},
			})
			release := publishPlan(t, client, p.admin, "load-"+engine, "", set)
			waitAdmitted(t, client, p.admin, release.CandidateRevision)
			var expected int32
			for _, target := range []int32{1, 0} {
				expected += 2
				idle.Store(target)
				deadline := time.Now().Add(8 * time.Second)
				for scrapes.Load() < expected && time.Now().Before(deadline) {
					time.Sleep(10 * time.Millisecond)
				}
				if scrapes.Load() < expected {
					t.Fatal("missing scrape round")
				}
				streak := 0
				for time.Now().Before(deadline) && streak < 5 {
					before := mocks[target].ChatRequests.Load()
					other := mocks[1-target].ChatRequests.Load()
					resp := chat(t, client, p.dataURL)
					_ = resp.Body.Close()
					delta := mocks[target].ChatRequests.Load() - before
					if resp.StatusCode != 200 || delta+mocks[1-target].ChatRequests.Load()-other != 1 {
						t.Fatalf("unexpected send status %d", resp.StatusCode)
					}
					var lookup, selection attribution.Record
					for len(facts.Records()) > 0 {
						r := <-facts.Records()
						switch r.Phase {
						case "engine_lookup":
							lookup = r
						case "target_selected":
							selection = r
						}
					}
					if delta == 1 {
						if streak == 4 && (lookup.Result != "fresh" || !lookup.SignalAgeKnown || lookup.SignalAgeMillis >= 15000 || lookup.SignalSource != engine+".prom.v1" || lookup.AttemptID == "" || lookup.AttemptID != selection.AttemptID || selection.EndpointID != endpoints[target].ID || selection.EndpointGeneration != "one" || facts.Dropped() != 0) {
							t.Fatalf("lookup %+v selection %+v", lookup, selection)
						}
						streak++
					} else {
						streak = 0
					}
					time.Sleep(20 * time.Millisecond)
				}
				if streak != 5 {
					t.Fatalf("replica %d did not win consistently", target)
				}
			}
		})
	}
}
