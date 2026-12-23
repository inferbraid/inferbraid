package pipeline

import (
	"fmt"
	"net/http"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Shared decision primitives used by both live Decide and read-only Explain.
// Keeping these rules in one place prevents diagnostics from silently
// disagreeing with the routing that serves real requests.

// builtinStage reports whether a stage runs in-process. An empty carrier is
// treated as a legacy builtin stage; external carriers (for example grpc)
// cannot be dialed from a side-effect-free diagnostic.
func builtinStage(stage planv1.Stage) bool {
	return stage.Carrier == "" || stage.Carrier == string(plugin.RuntimeBuiltin)
}

// scoreResultUsage applies the shared empty-score rule:
//   - degraded or optional with no scores -> skip the stage;
//   - required with no scores            -> fail, never treat as an empty vote.
func scoreResultUsage(stage planv1.Stage, result plugin.ScoreResult, degraded bool) (bool, error) {
	if degraded || (stage.Optional && len(result.Scores) == 0) {
		return false, nil
	}
	if len(result.Scores) == 0 {
		return false, &Fault{
			Class:  "l2_score_missing",
			Status: http.StatusServiceUnavailable,
			Cause:  fmt.Errorf("mount %q returned no scores", stage.MountID),
		}
	}
	return true, nil
}

// validatePoolSelection rechecks a selector result against the authorized
// candidate set and the stage pool allowlist before it becomes final.
func validatePoolSelection(candidates []plugin.Candidate, id string, stage planv1.Stage, namespace string) error {
	if !candidatePresent(candidates, id, "") || !stageAllowsPool(stage, namespace, id) {
		return illegalCandidate(id)
	}
	return nil
}

// validateEndpointSelection rechecks a picker result against the candidate
// set before it becomes final.
func validateEndpointSelection(candidates []plugin.Candidate, id string) (plugin.Candidate, error) {
	candidate, found := pluginCandidateByID(candidates, id)
	if !found {
		return plugin.Candidate{}, illegalCandidate(id)
	}
	return candidate, nil
}
