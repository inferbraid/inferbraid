package admin_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
)

func TestProbeUpstreamRejectsExplicitOutOfRangeTimeout(t *testing.T) {
	t.Parallel()
	var upstreamCalls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls.Add(1)
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer upstream.Close()
	srv := newProbeAdmin(t, true)
	srv.Tokens["timeout-check"] = admin.TokenGrant{
		Subject: "timeout-check",
		Permissions: map[string]bool{
			adminv1.PermissionDiagnosticsProbe: true,
			adminv1.PermissionCredentialRead:   true,
		},
	}
	for _, timeoutMs := range []int{1, 499, 10001, 60000} {
		body, err := json.Marshal(adminv1.ProbeUpstreamRequest{
			Kind: "self_hosted", Endpoint: upstream.URL, TimeoutMs: timeoutMs,
		})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
			"/admin/v1/namespaces/default/diagnostics/probe-upstream", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer timeout-check")
		res := httptest.NewRecorder()
		srv.Handler().ServeHTTP(res, req)
		if res.Code != http.StatusBadRequest {
			t.Fatalf("timeoutMs %d status = %d body=%s", timeoutMs, res.Code, res.Body.String())
		}
		var apiErr adminv1.APIError
		if err := json.Unmarshal(res.Body.Bytes(), &apiErr); err != nil ||
			apiErr.Code != adminv1.ErrorInvalidArgument {
			t.Fatalf("timeoutMs %d error = %s (%v)", timeoutMs, res.Body.String(), err)
		}
	}
	if upstreamCalls.Load() != 0 {
		t.Fatalf("out-of-range timeouts reached the upstream %d times", upstreamCalls.Load())
	}
}
