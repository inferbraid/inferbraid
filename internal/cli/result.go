package cli

import (
	"encoding/json"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
)

// Machine-readable CLI outcomes for automation.
const (
	OutcomeApplied      = "applied"
	OutcomeConflict     = "conflict"
	OutcomePreviewOK    = "preview_ok"
	OutcomePublished    = "published"
	OutcomeConverged    = "converged"
	OutcomeCommitted    = "committed"
	OutcomeNotConverged = "not_converged"
	OutcomeFailed       = "failed"
	OutcomeQueryFailed  = "query_failed"
	OutcomeTimedOut     = "timed_out"
	OutcomeExplainStub  = "explain_stub"
	OutcomeError        = "error"
)

// Result is the stable machine-readable CLI envelope.
type Result struct {
	Outcome      string          `json:"outcome"`
	Namespace    string          `json:"namespace,omitempty"`
	ReleaseGroup string          `json:"releaseGroup,omitempty"`
	BaseRevision string          `json:"baseRevision,omitempty"`
	ReleaseID    string          `json:"releaseId,omitempty"`
	Revision     string          `json:"revision,omitempty"`
	State        string          `json:"state,omitempty"`
	Message      string          `json:"message,omitempty"`
	Code         string          `json:"code,omitempty"`
	Issues       []adminv1.Issue `json:"issues,omitempty"`
	// Detail holds redacted command-specific payload (never credential material).
	Detail json.RawMessage `json:"detail,omitempty"`
}

// EncodeJSON returns a compact JSON encoding of the result.
func (r Result) EncodeJSON() ([]byte, error) {
	return json.Marshal(r)
}

// ClassifyRelease maps Admin release state to a machine-readable outcome.
// Partial member application stays Committed and is never reported as complete.
func ClassifyRelease(release adminv1.Release) Result {
	result := Result{
		Namespace:    "",
		ReleaseGroup: release.ReleaseGroup,
		BaseRevision: release.BaseRevision,
		ReleaseID:    release.ID,
		Revision:     release.CandidateRevision,
		State:        release.State,
		Issues:       release.Issues,
	}
	switch release.State {
	case "Converged":
		result.Outcome = OutcomeConverged
		result.Message = "release converged on all admitted members"
	case "Committed":
		result.Outcome = OutcomeCommitted
		result.Message = "release committed; not all members have applied"
	case "Failed", "Superseded":
		result.Outcome = OutcomeFailed
		result.Message = "release terminated without convergence"
	case "Accepted", "Validated", "Warming":
		result.Outcome = OutcomeNotConverged
		result.Message = "release has not reached committed or converged state"
	default:
		if release.State == "" {
			result.Outcome = OutcomeQueryFailed
			result.Message = "release state is unavailable"
			break
		}
		result.Outcome = OutcomeNotConverged
		result.Message = "release has not converged"
	}
	return result
}
