package httpserver_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/httpserver"
	"github.com/inferbraid/inferbraid/internal/dataplane/plan"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l1/failover"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func sendChat(t *testing.T, s *httpserver.Server, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://chat.example.test/gateway/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func addChatBackup(t *testing.T, s *httpserver.Server, p *planv1.Plan, primaryOffline bool) {
	t.Helper()
	backup := p.Pools[0]
	backup.ID = "pool-b"
	p.Pools = append(p.Pools, backup)
	if primaryOffline {
		dead := httptest.NewUnstartedServer(nil)
		address := "http://" + dead.Listener.Addr().String()
		dead.Close()
		p.Pools[0].StaticEndpoints = []planv1.StaticEndpoint{{ID: "dead", Generation: "g", Address: address, Selectable: true}}
		p.Pools[0].Capabilities = map[string]string{"streaming": "true"}
	} else {
		p.Pools[1].StaticEndpoints = []planv1.StaticEndpoint{{ID: "backup", Generation: "g", Address: backup.StaticEndpoints[0].Address, Selectable: true}}
	}
	route := &p.AuthorizedRoutes[0]
	route.PoolTargets = append(route.PoolTargets, planv1.PoolTarget{PoolID: "pool-b"})
	cfg := []byte(`{"order":["pool-a","pool-b"],"retryOn":["upstream_not_sent","transport_failed"],"maxAttempts":2}`)
	f, err := (failover.Factory{}).Create(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	s.Pipeline.L1Failovers = map[string]plugin.L1FailOverer{"fallback": f.(plugin.L1FailOverer)}
	p.Stages = append(p.Stages, planv1.Stage{MountID: "fallback", Scope: "route/chat/model-a", Category: "l1", Stage: plugin.StageFailover, Config: cfg})
}

func TestChatStreamingCapability(t *testing.T) {
	for _, tc := range []struct {
		name, stream string
		fallback     bool
		status       int
		calls        int64
	}{
		{"plain", "false", false, 200, 1}, {"stream", "true", false, 503, 0}, {"invalid", `"true"`, false, 400, 0},
		{"plain fallback", "false", true, 200, 1}, {"stream fallback", "true", true, 502, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int64
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); _, _ = io.WriteString(w, `{"choices":[]}`) }))
			defer up.Close()
			s := configuredServer(t, up.URL, allowingAuth{})
			p, _ := s.Plan.Load()
			p.Pools[0].Capabilities["streaming"] = "false"
			if tc.fallback {
				addChatBackup(t, s, &p, true)
			}
			s.Plan.Store(p)
			rec := sendChat(t, s, `{"model":"model-a","stream":`+tc.stream+`}`)
			if rec.Code != tc.status || calls.Load() != tc.calls {
				t.Fatalf("status %d calls %d body %s", rec.Code, calls.Load(), rec.Body)
			}
		})
	}
}

func TestChatFiltersBeforeWeightedSelection(t *testing.T) {
	var rejected, accepted atomic.Int64
	incompatible := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { rejected.Add(1) }))
	defer incompatible.Close()
	compatible := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		accepted.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, chatChunk+"data: [DONE]\n\n")
	}))
	defer compatible.Close()
	s := configuredServer(t, incompatible.URL, allowingAuth{})
	p, _ := s.Plan.Load()
	p.Pools[0].Capabilities["streaming"] = "false"
	p.Pools = append(p.Pools, planv1.BackendPool{
		ID: "pool-b", Kind: "self_hosted", UpstreamAuth: "none",
		Capabilities:    map[string]string{"streaming": "true"},
		StaticEndpoints: []planv1.StaticEndpoint{{ID: "b", Generation: "g", Address: compatible.URL, Selectable: true}},
	})
	route := &p.AuthorizedRoutes[0]
	route.PoolTargets[0].Weight = 99
	route.PoolTargets = append(route.PoolTargets, planv1.PoolTarget{PoolID: "pool-b", Weight: 1})
	s.Plan.Store(p)
	rec := sendChat(t, s, `{"model":"model-a","stream":true}`)
	if rec.Code != 200 || rejected.Load() != 0 || accepted.Load() != 1 {
		t.Fatalf("status %d incompatible %d compatible %d", rec.Code, rejected.Load(), accepted.Load())
	}
}

func TestChatResponseContract(t *testing.T) {
	const jsonType = "application/json"
	const sseType = "text/event-stream"
	limitBody := `{"data":"` + strings.Repeat("x", (4<<20)-11) + `"}`
	for _, tc := range []struct {
		name, contentType, body string
		stream                  bool
		upstream, status        int
	}{
		{"missing SSE", jsonType, `{"choices":[]}`, true, 200, 502},
		{"unexpected SSE", sseType, "data: [DONE]\n\n", false, 200, 502},
		{"missing body", jsonType, "", false, 200, 502},
		{"invalid JSON", jsonType, `{"choices":[`, false, 200, 502},
		{"null", jsonType, "null", false, 200, 502},
		{"array", jsonType, "[]", false, 200, 502},
		{"at limit", jsonType, limitBody, false, 200, 200},
		{"over limit", jsonType, limitBody + " ", false, 200, 502},
		{"upstream error", "text/plain", "busy", true, 503, 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int64
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(tc.upstream)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer up.Close()
			obs := &recordingObserver{events: make(chan plugin.Event, 16)}
			s := sseTerminalServer(t, up.URL, &leaseRecorder{}, obs)
			// Both targets are live. Even a failover plugin willing to retry
			// transport failures must not replay a sent request.
			p, _ := s.Plan.Load()
			addChatBackup(t, s, &p, false)
			s.Plan.Store(p)
			body := `{"model":"model-a"}`
			if tc.stream {
				body = `{"model":"model-a","stream":true}`
			}
			rec := sendChat(t, s, body)
			if rec.Code != tc.status || calls.Load() != 1 {
				t.Fatalf("status %d calls %d", rec.Code, calls.Load())
			}
			if tc.status != 502 && rec.Body.String() != tc.body {
				t.Fatal("response body changed")
			}
			terminal := "request.failed"
			if tc.status == 200 {
				terminal = "request.completed"
			}
			events := awaitTerminalEvents(t, obs, terminal, "usage")
			if payload := events[terminal].Payload; payload["status"] != tc.status || payload["attempts"] != 1 {
				t.Fatalf("terminal %+v", payload)
			}
		})
	}
}

func TestChatPoolStreamUsage(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		enabled, fallback, plain bool
		explicit, want, model    string
	}{
		{"enabled", true, false, false, "", "true", "provider"},
		{"explicit false", true, false, false, "false", "false", "provider"},
		{"explicit true", false, false, false, "true", "true", "provider"},
		{"plain", true, false, true, "", "", "provider"},
		{"backup enables", true, true, false, "", "true", "backup"},
		{"backup disables", false, true, false, "", "", "backup"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int64
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var in struct {
					Model   string                     `json:"model"`
					Stream  bool                       `json:"stream"`
					Options map[string]json.RawMessage `json:"stream_options"`
				}
				if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
					t.Error(err)
					return
				}
				if in.Model != tc.model || in.Stream == tc.plain || string(in.Options["include_usage"]) != tc.want ||
					(tc.fallback && string(in.Options["vendor"]) != "9007199254740993") || (tc.plain && in.Options != nil) {
					t.Errorf("upstream request %+v", in)
				}
				if !in.Stream {
					_, _ = io.WriteString(w, `{"choices":[]}`)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, chatChunk)
				if string(in.Options["include_usage"]) == "true" {
					_, _ = io.WriteString(w, chatUsage)
				}
				_, _ = io.WriteString(w, "data: [DONE]\n\n")
			}))
			defer up.Close()
			obs := &recordingObserver{events: make(chan plugin.Event, 32)}
			base := sseTerminalServer(t, up.URL, &leaseRecorder{}, obs)
			p, _ := base.Plan.Load()
			if tc.fallback {
				addChatBackup(t, base, &p, true)
				p.Pools[1].UpstreamModel = "backup"
			}
			rt := &httpserver.Runtime{Runner: base.Pipeline, Observers: base.Observers, ProtocolUses: map[string]func(context.Context) error{}}
			for i := range p.Pools {
				pool := &p.Pools[i]
				enabled := tc.enabled
				if tc.fallback && i == 0 {
					enabled = !enabled
				}
				pool.ProtocolMountID = pool.ID + "-protocol"
				rt.ProtocolUses[pool.ProtocolMountID] = func(context.Context) error { return nil }
				p.Stages = append(p.Stages, planv1.Stage{
					MountID: pool.ProtocolMountID, Scope: "pool/" + pool.ID,
					Category: string(plugin.CategoryProtocol), Stage: plugin.StageEncodeUpstream,
					Carrier: string(plugin.RuntimeBuiltin), PluginName: "openai-chat", PluginVersion: "builtin",
					Config: []byte(fmt.Sprintf(`{"includeStreamUsage":%t,"modelAliases":{"model-a":"provider"}}`, enabled)),
				})
			}
			if err := rt.PrepareProtocolBindings(p); err != nil {
				t.Fatal(err)
			}
			base.Plan.StoreRuntime(p, rt, nil)
			s := httpserver.NewWithOptions(base.Pipeline, httpserver.Options{Client: base.Client, Listener: "data", PlanRequired: true, Pin: func(bool) (*plan.PinnedPlan, func(), error) {
				pin, _ := base.Plan.PinForRequest()
				return pin, pin.Release, nil
			}})
			extra := ""
			if tc.fallback {
				extra = `,"stream_options":{"vendor":9007199254740993}`
			}
			if tc.explicit != "" {
				extra = `,"stream_options":{"include_usage":` + tc.explicit + "}"
			}
			rec := sendChat(t, s, fmt.Sprintf(`{"model":"model-a","stream":%t%s}`, !tc.plain, extra))
			if rec.Code != 200 || calls.Load() != 1 {
				t.Fatalf("status %d calls %d body %s", rec.Code, calls.Load(), rec.Body)
			}
			events := awaitTerminalEvents(t, obs, "request.completed", "usage")
			usage := events["usage"].Payload["usage"].(meta.Usage)
			want := meta.UsageMissing
			if tc.want == "true" {
				want = meta.UsageReported
				if usage.TotalTokens == nil || *usage.TotalTokens != 3 {
					t.Errorf("tokens %+v", usage)
				}
			}
			if usage.Availability != want || events["request.completed"].Payload["usageAvailability"] != string(want) {
				t.Fatalf("usage %+v terminal %+v", usage, events["request.completed"])
			}
		})
	}
}
