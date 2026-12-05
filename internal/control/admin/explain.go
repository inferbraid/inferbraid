package admin

import (
	"context"
	"encoding/json"
	"net/http"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
)

// AppliedPlanProvider returns the target release-group applied plan used by
// side-effect-free Explain diagnostics.
type AppliedPlanProvider interface {
	AppliedPlan(ctx context.Context) (planv1.Plan, bool, error)
}

// Explainer runs a redacted, side-effect-free diagnostic against an applied plan.
type Explainer interface {
	Explain(ctx context.Context, in adminv1.ExplainRequest, plan planv1.Plan) (adminv1.ExplainResponse, error)
}

func (s *Server) handleExplain(w http.ResponseWriter, r *http.Request) {
	grant, ok := s.authorize(w, r, adminv1.PermissionDiagnosticsExplain, "", "")
	if !ok {
		return
	}
	_ = grant
	if s.Explainer == nil || s.AppliedPlan == nil {
		message := s.ExplainUnavailableReason
		if message == "" {
			message = "explain diagnostics are not wired"
		}
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorUnavailable, Message: message,
			Status: http.StatusServiceUnavailable,
		})
		return
	}
	var request adminv1.ExplainRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorInvalidArgument, Message: "invalid explain request",
			Status: http.StatusBadRequest,
		})
		return
	}
	if request.Namespace == "" {
		request.Namespace = adminv1.DefaultNamespace
	}
	if request.EntryID == "" || request.Path == "" {
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorInvalidArgument, Message: "entryId and path are required",
			Status: http.StatusBadRequest,
		})
		return
	}
	plan, applied, err := s.AppliedPlan.AppliedPlan(r.Context())
	if err != nil {
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorUnavailable, Message: "applied plan unavailable",
			Status: http.StatusServiceUnavailable,
		})
		return
	}
	if !applied {
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorUnavailable, Message: "no applied plan for explain",
			Status: http.StatusServiceUnavailable,
		})
		return
	}
	response, err := s.Explainer.Explain(r.Context(), request, plan)
	if err != nil {
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorUnavailable, Message: err.Error(),
			Status: http.StatusServiceUnavailable,
		})
		return
	}
	writeJSON(w, http.StatusOK, response)
}
