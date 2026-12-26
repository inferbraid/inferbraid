// Package scorecheck validates a score batch against the host candidate set.
package scorecheck

import (
	"fmt"
	"math"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Validate allows partial scores. The pipeline owns required-stage semantics.
func Validate(candidates []plugin.Candidate, scores []plugin.CandidateScore) *plugin.Error {
	allowed := make(map[string]struct{}, len(candidates))
	for _, c := range candidates {
		allowed[c.ID] = struct{}{}
	}
	seen := make(map[string]struct{}, len(scores))
	for _, s := range scores {
		if _, ok := allowed[s.CandidateID]; !ok {
			return plugin.NewError(plugin.KindInvalidOutput, "unknown_candidate", fmt.Sprintf("score for unknown candidate %q", s.CandidateID))
		}
		if _, dup := seen[s.CandidateID]; dup {
			return plugin.NewError(plugin.KindInvalidOutput, "duplicate_score", fmt.Sprintf("duplicate score for candidate %q", s.CandidateID))
		}
		seen[s.CandidateID] = struct{}{}
		if math.IsNaN(s.Score) || math.IsInf(s.Score, 0) || s.Score < 0 || s.Score > 1 {
			return plugin.NewError(plugin.KindInvalidOutput, "score_out_of_range", fmt.Sprintf("score for %q must be finite in [0,1]", s.CandidateID))
		}
	}
	return nil
}
