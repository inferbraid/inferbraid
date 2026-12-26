package grpccarrier

import (
	"slices"

	"github.com/inferbraid/inferbraid/internal/plugins/scorecheck"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func validateFilterIDs(candidates []plugin.Candidate, ids []string) error {
	allowed := make(map[string]struct{}, len(candidates))
	for _, c := range candidates {
		allowed[c.ID] = struct{}{}
	}
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, ok := allowed[id]; !ok {
			return plugin.NewError(plugin.KindInvalidOutput, "unknown_candidate", "filter returned unknown candidate")
		}
		if _, dup := seen[id]; dup {
			return plugin.NewError(plugin.KindInvalidOutput, "duplicate_candidate", "filter returned duplicate candidate")
		}
		seen[id] = struct{}{}
	}
	return nil
}

func validateScores(candidates []plugin.Candidate, scores []plugin.CandidateScore) error {
	// Convert a nil *plugin.Error to a nil error interface.
	err := scorecheck.Validate(candidates, scores)
	if err == nil {
		return nil
	}
	return err
}

func validateSelect(candidates []plugin.Candidate, id string) error {
	if id == "" {
		return nil
	}
	for _, c := range candidates {
		if c.ID == id {
			return nil
		}
	}
	return plugin.NewError(plugin.KindInvalidOutput, "unknown_candidate", "select returned unknown candidate")
}

func validatePreferred(candidates []plugin.Candidate, ids []string) error {
	return validateFilterIDs(candidates, ids)
}

func readOnlyMode(mode plugin.CallMode) bool {
	return mode == plugin.CallModeShadow || mode == plugin.CallModeExplain
}

func assertReadOnlyAllowed(mode plugin.CallMode, stage string, supportsShadow, supportsExplain bool) error {
	switch mode {
	case plugin.CallModeShadow:
		if !supportsShadow {
			return plugin.NewError(plugin.KindUnavailable, "shadow_unsupported", "plugin does not declare shadow support")
		}
	case plugin.CallModeExplain:
		if !supportsExplain {
			return plugin.NewError(plugin.KindUnavailable, "explain_unsupported", "plugin does not declare explain support")
		}
	default:
		return nil
	}
	// Side-effect stages are never allowed under isolated read-only trials.
	if slices.Contains([]string{
		plugin.StageRequestAdmit,
		plugin.StageAdmit,
		plugin.StagePostSchedule,
		plugin.StageRenewLease,
		plugin.StageReleaseLease,
		plugin.StageOnFinish,
	}, stage) {
		return plugin.NewError(plugin.KindInvalidOutput, "readonly_forbidden", "shadow/explain cannot invoke side-effect stages")
	}
	return nil
}
