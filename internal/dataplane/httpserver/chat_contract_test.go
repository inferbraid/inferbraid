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
