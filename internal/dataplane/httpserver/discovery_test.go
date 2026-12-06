package httpserver_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/discovery"
)

type discoveryClock struct{ now time.Time }

func (c *discoveryClock) Now() time.Time { return c.now }

func TestGatewayDiscoveryExpiresWithoutRequestTimeRefresh(t *testing.T) {
	t.Parallel()

	var upstreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls.Add(1)
		_, _ = io.WriteString(w, `{"choices":[]}`)
	}))
	t.Cleanup(upstream.Close)

	server := readinessServer(t, readinessOptions{upstream: upstream.URL})
	applied, _ := server.Plan.Load()
	applied.ReleaseGroup = "fixture"
	applied.Pools[0].UID = "pool-1"
	applied.Pools[0].DiscoveryBindingID = "binding-1"
	applied.Pools[0].StaticEndpoints = nil
	server.Plan.Store(applied)
	clk := &discoveryClock{now: time.Unix(1, 0)}
	view := discovery.NewView(clk, 30*time.Second)
	server.Pipeline.Endpoints = discovery.ViewResolver{View: view, Mode: discovery.Strict}
	scope := syncv1.StreamScope{
		Kind: syncv1.StreamEndpoints, ReleaseGroup: applied.ReleaseGroup, PoolUID: "pool-1", BindingID: "binding-1",
	}
	view.BeginSession("session-1")
	refresh, err := view.BeginRefresh(scope, "refresh-1")
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte(`{"endpoints":[{"id":"ep-1","generation":"g-1","address":"` + upstream.URL + `"}]}`)
	if err := view.ApplyRefresh(syncv1.RefreshResult{
		Scope: scope, Version: "1", Digest: discovery.Digest(payload), Snapshot: payload,
		RefreshID: refresh.RefreshID, SessionGeneration: refresh.SessionGeneration,
	}); err != nil {
		t.Fatal(err)
	}
	request := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		server.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost,
			"http://chat.example.test/gateway/v1/chat/completions", strings.NewReader(`{"model":"model-a"}`)))
		return rec
	}
	if rec := request(); rec.Code != http.StatusOK || upstreamCalls.Load() != 1 {
		t.Fatalf("fresh inventory: status=%d, upstream calls=%d, body=%s", rec.Code, upstreamCalls.Load(), rec.Body.String())
	}
	clk.now = clk.now.Add(30 * time.Second)
	rec := request()
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusServiceUnavailable || body["reason"] != "discovery_expired" || upstreamCalls.Load() != 1 {
		t.Fatalf("expired inventory: status=%d, upstream calls=%d, body=%v", rec.Code, upstreamCalls.Load(), body)
	}
}
