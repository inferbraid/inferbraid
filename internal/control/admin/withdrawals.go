package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/withdrawal"
)

// WithdrawalService is the thin Admin boundary over the withdrawal package.
type WithdrawalService interface {
	Create(ctx context.Context, in withdrawal.CreateRequest) (withdrawal.Operation, error)
	Get(ctx context.Context, id string) (withdrawal.Operation, error)
	ConfirmIngress(ctx context.Context, id string, in withdrawal.IngressConfirmation) (withdrawal.Operation, error)
	ConfirmTermination(ctx context.Context, id string, in withdrawal.TerminationConfirmation) (withdrawal.Operation, error)
}

func (s *Server) handleCreateWithdrawal(w http.ResponseWriter, r *http.Request) {
	if s.Withdrawals == nil {
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorUnavailable, Message: "withdrawals not configured",
			Status: http.StatusServiceUnavailable,
		})
		return
	}
	var body adminv1.WithdrawalRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorInvalidArgument, Message: "invalid withdrawal body",
			Status: http.StatusBadRequest,
		})
		return
	}
	if _, ok := s.authorize(w, r, adminv1.PermissionWithdrawalCreate, "", body.ReleaseGroup); !ok {
		return
	}
	op, err := s.Withdrawals.Create(r.Context(), withdrawal.CreateRequest{
		ID:                  body.RequestID,
		ReleaseGroup:        body.ReleaseGroup,
		InstanceID:          body.InstanceID,
		AdmissionGeneration: body.AdmissionGeneration,
		SessionGeneration:   body.SessionGeneration,
		IngressCoverage:     append([]string(nil), body.IngressCoverage...),
		CoverageVersion:     body.CoverageVersion,
	})
	if err != nil {
		writeWithdrawalError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, toAdminWithdrawal(op))
}

func (s *Server) handleGetWithdrawal(w http.ResponseWriter, r *http.Request) {
	if s.Withdrawals == nil {
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorUnavailable, Message: "withdrawals not configured",
			Status: http.StatusServiceUnavailable,
		})
		return
	}
	op, ok := s.authorizeWithdrawal(w, r, adminv1.PermissionWithdrawalRead)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, toAdminWithdrawal(op))
}

func (s *Server) authorizeWithdrawal(w http.ResponseWriter, r *http.Request, permission string) (withdrawal.Operation, bool) {
	grant, ok := s.authorize(w, r, permission, "", "")
	if !ok {
		return withdrawal.Operation{}, false
	}
	op, err := s.Withdrawals.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeWithdrawalError(w, err)
		return withdrawal.Operation{}, false
	}
	if len(grant.ReleaseGroups) != 0 && !grant.ReleaseGroups[op.ReleaseGroup] {
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorForbidden, Message: "permission or resource scope denied", Status: http.StatusForbidden,
		})
		return withdrawal.Operation{}, false
	}
	return op, true
}

func (s *Server) handleConfirmIngress(w http.ResponseWriter, r *http.Request) {
	if s.Withdrawals == nil {
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorUnavailable, Message: "withdrawals not configured",
			Status: http.StatusServiceUnavailable,
		})
		return
	}
	var body adminv1.Confirmation
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorInvalidArgument, Message: "invalid confirmation body",
			Status: http.StatusBadRequest,
		})
		return
	}
	if _, ok := s.authorizeWithdrawal(w, r, adminv1.PermissionWithdrawalConfirm); !ok {
		return
	}
	op, err := s.Withdrawals.ConfirmIngress(r.Context(), r.PathValue("id"), withdrawal.IngressConfirmation{
		RequestID:          body.RequestID,
		CoverageVersion:    body.Generation,
		Evidence:           body.Evidence,
		IncompleteCoverage: body.IncompleteCoverage,
	})
	if err != nil {
		writeWithdrawalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toAdminWithdrawal(op))
}

func (s *Server) handleConfirmTermination(w http.ResponseWriter, r *http.Request) {
	if s.Withdrawals == nil {
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorUnavailable, Message: "withdrawals not configured",
			Status: http.StatusServiceUnavailable,
		})
		return
	}
	var body adminv1.Confirmation
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorInvalidArgument, Message: "invalid confirmation body",
			Status: http.StatusBadRequest,
		})
		return
	}
	if _, ok := s.authorizeWithdrawal(w, r, adminv1.PermissionWithdrawalConfirm); !ok {
		return
	}
	op, err := s.Withdrawals.ConfirmTermination(r.Context(), r.PathValue("id"), withdrawal.TerminationConfirmation{
		RequestID: body.RequestID,
		Evidence:  body.Evidence,
	})
	if err != nil {
		writeWithdrawalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toAdminWithdrawal(op))
}

func toAdminWithdrawal(op withdrawal.Operation) adminv1.Withdrawal {
	return adminv1.Withdrawal{
		ID:                   op.ID,
		ReleaseGroup:         op.ReleaseGroup,
		InstanceID:           op.InstanceID,
		State:                op.State,
		IngressConfirmed:     op.IngressConfirmed,
		DataPlaneDraining:    op.DataPlaneDraining,
		InstanceDrained:      op.InstanceDrained,
		TerminationConfirmed: op.TerminationConfirmed,
		LosslessComplete:     op.LosslessComplete,
		ForceCancelCount:     op.ForceCancelCount,
		CoverageVersion:      op.CoverageVersion,
		Evidence:             op.Evidence,
	}
}

func writeWithdrawalError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, withdrawal.ErrNotFound):
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorNotFound, Message: err.Error(), Status: http.StatusNotFound,
		})
	case errors.Is(err, withdrawal.ErrConflict), errors.Is(err, withdrawal.ErrPaused):
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorConflict, Message: err.Error(), Status: http.StatusConflict,
		})
	case errors.Is(err, withdrawal.ErrInvalid):
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorInvalidArgument, Message: err.Error(), Status: http.StatusBadRequest,
		})
	default:
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorUnavailable, Message: err.Error(), Status: http.StatusInternalServerError,
		})
	}
}
