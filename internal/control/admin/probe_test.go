package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
)

func TestProbeUpstreamParsesModels(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o"},{"id":"gpt-4o-mini"}]}`))
	}))
	defer upstream.Close()

	st, err := sqlite.Open(t.TempDir() + "/probe.db")
	if err != nil {
		t.Fatal(err)
	}
	srv := admin.New(st, registry.New())
	srv.ProbeHTTP = transport.NewHTTPClientWithOptions(transport.Options{
		RequestTimeout: 5 * time.Second,
		AllowLoopback:  true,
	})

	body, _ := json.Marshal(adminv1.ProbeUpstreamRequest{
		Kind: "self_hosted", Endpoint: upstream.URL, ProbePath: "/v1/models", TimeoutMs: 2000,
	})
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/admin/v1/namespaces/default/diagnostics/probe-upstream", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer test-token")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var response adminv1.ProbeUpstreamResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if !response.OK || response.ProbeOrigin != "control-plane" || response.ModelCount != 2 {
		t.Fatalf("response = %#v", response)
	}
}
