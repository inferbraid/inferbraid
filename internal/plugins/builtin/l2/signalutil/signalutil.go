// Package signalutil provides shared signal lookup and score helpers for L2 builtins.
package signalutil

import (
	"math"
	"strconv"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Reader is the P-05 scheduling signal view consumed by L2 scorers/filters.
type Reader interface {
	Fresh(endpointID, generation, name, source string) (plugin.Signal, bool)
	View(endpointID, generation, sourceFilter string) []plugin.Signal
	LookupAnySource(endpointID, generation, name string) (plugin.Signal, bool)
}

// ValidateScore rejects NaN/Inf and values outside [0,1].
func ValidateScore(score float64) error {
	if math.IsNaN(score) || math.IsInf(score, 0) || score < 0 || score > 1 {
		return plugin.NewError(plugin.KindInvalidOutput, "score_out_of_range", "score must be in [0,1]")
	}
	return nil
}

// Clamp01 maps v into [0,1].
func Clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// AttrFloat reads a float from candidate attrs.
func AttrFloat(attrs map[string]string, key string) (float64, bool) {
	if attrs == nil {
		return 0, false
	}
	raw, ok := attrs[key]
	if !ok || raw == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return 0, false
	}
	return f, true
}

// CandidateIDs returns the ID set for membership checks.
func CandidateIDs(candidates []plugin.Candidate) map[string]plugin.Candidate {
	out := make(map[string]plugin.Candidate, len(candidates))
	for _, c := range candidates {
		out[c.ID] = c
	}
	return out
}
