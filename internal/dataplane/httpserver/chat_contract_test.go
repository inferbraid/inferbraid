package httpserver_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/httpserver"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l1/failover"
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

func addChatBackup(t *testing.T, s *httpserver.Server, p *planv1.Plan) {
	t.Helper()
	backup := p.Pools[0]
	backup.ID = "pool-b"
	p.Pools = append(p.Pools, backup)
	dead := httptest.NewUnstartedServer(nil)
	address := "http://" + dead.Listener.Addr().String()
	dead.Close()
	p.Pools[0].StaticEndpoints = []planv1.StaticEndpoint{{ID: "dead", Generation: "g", Address: address, Selectable: true}}
	p.Pools[0].Capabilities = map[string]string{"streaming": "true"}
	route := &p.AuthorizedRoutes[0]
	route.PoolTargets = append(route.PoolTargets, planv1.PoolTarget{PoolID: "pool-b"})
	cfg := []byte(`{"order":["pool-a","pool-b"],"retryOn":["upstream_not_sent"],"maxAttempts":2}`)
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
				addChatBackup(t, s, &p)
			}
			s.Plan.Store(p)
			rec := sendChat(t, s, `{"model":"model-a","stream":`+tc.stream+`}`)
			if rec.Code != tc.status || calls.Load() != tc.calls {
				t.Fatalf("status %d calls %d body %s", rec.Code, calls.Load(), rec.Body)
			}
		})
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
