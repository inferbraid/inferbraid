package full_test

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/app"
	"github.com/inferbraid/inferbraid/internal/dataplane/attribution"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

// TestEngineScoreComparison runs all arms through the same gateway and mock pair.
func TestEngineScoreComparison(t *testing.T) {
	if os.Getenv("IB_A4_ENGINE") != "1" {
		t.Skip("run bash scripts/test-a4-engine.sh")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	mode := os.Getenv("IB_A4_MODE")
	if mode != "plain" && mode != "receipts" {
		t.Fatalf("invalid engine comparison mode %q", mode)
	}
	receipt := filepath.Join(dir, "receipts")
	if mode == "receipts" {
		if err := os.WriteFile(receipt, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("IB_A4_RECEIPTS", receipt)
	}
	socket := filepath.Join(dir, "score.sock")
	stopScore := quotaProcess(t, "/score1", "-socket", socket)
	awaitGovernance(t, func() bool { _, err := os.Stat(socket); return err == nil })
	catalog := filepath.Join(dir, "plugins.json")
	data, err := developmentCatalog([]map[string]any{{
		"name": "stream-score", "version": "v1", "implementationId": "example/stream-score/1",
		"category": "l2", "stages": []string{"Score"}, "socket": socket,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(catalog, data, 0o600); err != nil {
		t.Fatal(err)
	}
	facts := attribution.New(512)
	host := startFullProcess(t, tempStore(t), func(opt *app.ServeOptions) {
		opt.DevelopmentPlugins = true
		opt.PluginCatalogFile = catalog
		opt.Attribution = facts
	})
	defer host.stop(t)
	client := &http.Client{Timeout: 5 * time.Second}
	mocks := []*mockopenai.Server{mockopenai.New(), mockopenai.New()}
	endpoints := make([]adminv1.Endpoint, 0, len(mocks))
	var scrapes [2]atomic.Int32
	for i, mock := range mocks {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/metrics" {
				_, _ = fmt.Fprintf(w, "vllm:num_requests_waiting %d\n", 99*(1-i))
				scrapes[i].Add(1)
				return
			}
			mock.Handler().ServeHTTP(w, r)
		}))
		t.Cleanup(srv.Close)
		endpoints = append(endpoints, adminv1.Endpoint{ID: []string{"a", "b"}[i], Address: srv.URL, Generation: "1", Selectable: true, Capabilities: map[string]string{"score": "1"}})
	}
	set := putFullDeclarations(t, client, host.admin, endpoints[0].Address, endpoints[1].Address, "self_hosted")
	ns := host.admin + "/admin/v1/namespaces/default"
	rev := putDeclaration(t, client, ns+"/plugins/stream-score/versions/v1", "", adminv1.PluginVersionSpec{Category: "l2", Carrier: "grpc", ImplementationID: "example/stream-score/1", Stages: []string{"Score"}})
	var base, baseline string
	var staticSelection []adminv1.ResourceSelection
	var receipts strings.Builder
	var successfulRPCs int
	for _, arm := range []string{"weighted", "engine", "external", "restore"} {
		pool := adminv1.BackendPoolSpec{
			Kind: "self_hosted", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"}, UpstreamAuth: "none", UpstreamModel: "mock-a",
			Capabilities: map[string]string{"operation": "openai.chat", "streaming": "true"}, StaticEndpoints: endpoints,
			L2Pipeline: adminv1.StagePipeline{Pick: []adminv1.PluginMount{{Active: "pick@builtin", Config: json.RawMessage(`{"mode":"topk-weighted","topK":2,"inflightPenalty":0}`)}}},
		}
		switch arm {
		case "engine":
			pool.MetricsCollectors = []adminv1.PluginMount{{Active: "vllm@builtin"}}
			pool.L2Pipeline.Score = []adminv1.PluginMount{{Active: "engine-load@builtin", Config: json.RawMessage(`{"metric":"queue"}`)}}
		case "external":
			pool.L2Pipeline.Score = []adminv1.PluginMount{{Active: "stream-score@v1", Config: json.RawMessage(`{"preferredId":"a","weight":1}`)}}
		}
		sel := staticSelection
		if arm != "restore" {
			set.poolA = putDeclaration(t, client, ns+"/pools/pool-a", set.poolA, pool)
			sel = selections(set)
		}
		if arm == "external" {
			sel = append(sel, adminv1.ResourceSelection{Kind: "PluginVersion", Namespace: "default", Name: "stream-score@v1", Revision: rev})
		}
		previous := base
		base = submitQuota(t, client, host, adminv1.ReleaseRequest{RequestID: "compare-" + arm, ReleaseGroup: fullGroup, BaseRevision: base, Selections: sel})
		if arm == "weighted" {
			baseline = base
			// Replay the original versions, including the route's zero-weight target.
			staticSelection = sel
		}
		if arm == "restore" && (base == baseline || base == previous) {
			t.Fatal("static restore must use a new revision")
		}
		if arm == "engine" {
			// The next round begins after the scheduler has stored the first batch.
			deadline := time.Now().Add(12 * time.Second)
			for scrapes[0].Load() < 2 || scrapes[1].Load() < 2 {
				if time.Now().After(deadline) {
					t.Fatal("missing second vLLM scrape round")
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
		var counts [2]int
		requests := 32
		if arm == "restore" {
			requests = 1
		}
		for range requests {
			beforeA, beforeB := mocks[0].ChatRequests.Load(), mocks[1].ChatRequests.Load()
			resp := chat(t, client, host.dataURL)
			_ = resp.Body.Close()
			id := resp.Header.Get("X-Request-Id")
			if resp.StatusCode != 200 || id == "" {
				t.Fatalf("%s status=%d id=%q", arm, resp.StatusCode, id)
			}
			var selected string
			var lookup, calls, external, weighted int
			for len(facts.Records()) > 0 {
				r := <-facts.Records()
				if r.RequestID != id || r.Revision != base {
					continue
				}
				switch r.Phase {
				case "target_selected":
					if selected != "" || r.PoolID != "pool-a" || r.EndpointGeneration != "1" {
						t.Fatal(r)
					}
					selected = r.EndpointID
				case "engine_lookup":
					if r.Result != "fresh" || r.SignalName != "inferbraid.load.waiting_requests" || !r.SignalAgeKnown || r.SignalAgeMillis >= 15000 || r.SignalSource != "vllm.prom.v1" {
						t.Fatal(r)
					}
					lookup++
				case "called":
					if r.Implementation == "stream-score" && r.Stage == "Score" && r.Carrier == "grpc" {
						calls++
					}
				case "returned":
					if r.Implementation == "stream-score" && r.Stage == "Score" && r.Carrier == "grpc" && r.Result == "ok" {
						external++
					}
					if r.Implementation == "weighted" && r.Stage == "Select" && r.Result == "ok" {
						weighted++
					}
				}
			}
			if weighted != 1 || facts.Dropped() != 0 || lookup != boolCount(arm == "engine") || calls != external || external != boolCount(arm == "external") {
				t.Fatalf("%s L1=%d lookup=%d calls=%d external=%d drops=%d", arm, weighted, lookup, calls, external, facts.Dropped())
			}
			successfulRPCs += external
			if mode == "receipts" {
				if arm == "external" {
					receipts.WriteString(id + "\n")
				}
				got, err := os.ReadFile(receipt)
				if err != nil || string(got) != receipts.String() {
					t.Fatalf("%s unexpected scorer receipts: %v", arm, err)
				}
			}
			want := expectedReplica(arm, id)
			da, db := mocks[0].ChatRequests.Load()-beforeA, mocks[1].ChatRequests.Load()-beforeB
			if selected != endpoints[want].ID || da+db != 1 || int(db) != want {
				t.Fatalf("%s selected=%s want=%d upstream=(%d,%d)", arm, selected, want, da, db)
			}
			counts[want]++
		}
		t.Logf("%s A=%d B=%d cumulative Score RPCs=%d revision=%s", arm, counts[0], counts[1], successfulRPCs, base)
		if arm == "external" {
			stopScore()
			beforeA, beforeB := mocks[0].ChatRequests.Load(), mocks[1].ChatRequests.Load()
			resp := chat(t, client, host.dataURL)
			_ = resp.Body.Close()
			id := resp.Header.Get("X-Request-Id")
			failed := false
			for len(facts.Records()) > 0 {
				r := <-facts.Records()
				if r.RequestID != id || r.Revision != base {
					continue
				}
				if r.Phase == "target_selected" || r.Phase == "score_skipped" {
					t.Fatal(r)
				}
				if r.Implementation == "stream-score" && r.Stage == "Score" && r.Phase == "returned" && r.Result == "error" {
					failed = true
				}
			}
			if resp.StatusCode != http.StatusServiceUnavailable || facts.Dropped() != 0 || !failed || mocks[0].ChatRequests.Load() != beforeA || mocks[1].ChatRequests.Load() != beforeB {
				t.Fatalf("required scorer unavailable: status=%d failure evidence=%t upstream deltas=(%d,%d)", resp.StatusCode, failed, mocks[0].ChatRequests.Load()-beforeA, mocks[1].ChatRequests.Load()-beforeB)
			}
			t.Log("required Score unavailable: 503, zero upstream calls")
		}
	}
	t.Logf("completed engine comparison mode=%s", mode)
}

func boolCount(ok bool) int {
	if ok {
		return 1
	}
	return 0
}

// Check the actual host seed. Live request IDs are generated by the gateway.
func expectedReplica(arm, id string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(id))
	fraction := float64(h.Sum32()) / float64(math.MaxUint32)
	switch arm {
	case "engine":
		return boolCount(fraction*1.01 < 1) // B first, A has weight 1/(1+99).
	case "external":
		return boolCount(fraction*(1+1e-6) >= 1) // Pick floors zero weights.
	default:
		return boolCount(fraction*2 >= 1)
	}
}
