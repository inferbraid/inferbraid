// Package scorecheck validates a score batch against the host candidate set.
package scorecheck

import (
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
			return plugin.NewError(plugin.KindInvalidOutput, "unknown_candidate", "score for unknown candidate")
		}
		if _, dup := seen[s.CandidateID]; dup {
			return plugin.NewError(plugin.KindInvalidOutput, "duplicate_score", "duplicate score for candidate")
		}
		seen[s.CandidateID] = struct{}{}
		if math.IsNaN(s.Score) || math.IsInf(s.Score, 0) || s.Score < 0 || s.Score > 1 {
			return plugin.NewError(plugin.KindInvalidOutput, "score_out_of_range", "score must be finite in [0,1]")
		}
	}
	return nil
}
