package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
)

type stubPlanProvider struct {
	plan    planv1.Plan
	applied bool
}

func (s stubPlanProvider) AppliedPlan(context.Context) (planv1.Plan, bool, error) {
	return s.plan, s.applied, nil
}

type stubExplainer struct{}

func (stubExplainer) Explain(
	_ context.Context,
	_ adminv1.ExplainRequest,
	plan planv1.Plan,
) (adminv1.ExplainResponse, error) {
	return adminv1.ExplainResponse{
		Revision: plan.Revision,
		Trace:    json.RawMessage(`{"redacted":true,"sideEffects":[],"events":[{"stage":"Select","status":"evaluated"}]}`),
	}, nil
}

func TestExplainRequiresDiagnosticsPermissionAndAppliedPlan(t *testing.T) {
	t.Parallel()
	server := admin.New(nil, registry.New())
	server.AppliedPlan = stubPlanProvider{plan: planv1.Plan{Revision: "rev-1"}, applied: true}
	server.Explainer = stubExplainer{}

	req := httptest.NewRequestWithContext(
		context.Background(), http.MethodPost, "/admin/v1/diagnostics/explain",
		bytes.NewReader([]byte(`{"namespace":"default","entryId":"chat","path":"/v1/chat/completions","model":"m"}`)),
	)
	req.Header.Set("Authorization", "Bearer test-token")
	rr := httptest.NewRecorder()
	server.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	var response adminv1.ExplainResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Revision != "rev-1" {
		t.Fatalf("revision=%q", response.Revision)
	}

	denied := httptest.NewRequestWithContext(
		context.Background(), http.MethodPost, "/admin/v1/diagnostics/explain",
		bytes.NewReader([]byte(`{"entryId":"chat","path":"/v1/chat/completions"}`)),
	)
	denied.Header.Set("Authorization", "Bearer missing")
	rr = httptest.NewRecorder()
	server.Handler().ServeHTTP(rr, denied)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("denied status=%d", rr.Code)
	}
}
