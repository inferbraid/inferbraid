package pipeline

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"testing"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Both built-in and protobuf scorers enter merge with decoded scores.
func BenchmarkScoreMerge(b *testing.B) {
	for _, n := range []int{2, 32, 512} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			candidates := make([]plugin.Candidate, n)
			scores := make([]plugin.CandidateScore, n)
			for i := range candidates {
				id := fmt.Sprint(i)
				candidates[i].ID = id
				scores[i] = plugin.CandidateScore{CandidateID: id, Score: 0.5}
			}
			b.ReportAllocs()
			for b.Loop() {
				if err := newScoreAggregator().merge(candidates, scores, 1); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestScoreMergeRejectsEntireInvalidBatch(t *testing.T) {
	candidates := []plugin.Candidate{{ID: "a"}, {ID: "b"}}
	for _, tc := range []struct {
		id    string
		value float64
		code  string
	}{
		{"b", math.NaN(), "score_out_of_range"},
		{"b", math.Inf(1), "score_out_of_range"},
		{"b", math.Inf(-1), "score_out_of_range"},
		{"b", -0.1, "score_out_of_range"},
		{"b", 1.1, "score_out_of_range"},
		{"a", 1, "duplicate_score"},
		{"other", 1, "unknown_candidate"},
	} {
		agg := newScoreAggregator()
		err := agg.merge(candidates, []plugin.CandidateScore{{CandidateID: "a", Score: 1}, {CandidateID: tc.id, Score: tc.value}}, 1)
		cause, ok := errors.AsType[*plugin.Error](err)
		if !ok || cause.Code != tc.code || cause.Kind != plugin.KindInvalidOutput || len(agg.totals) != 0 || len(agg.weights) != 0 {
			t.Errorf("%+v: error=%v aggregate=%+v", tc, err, agg)
		}
	}
}

func TestScoreMergePreservesExplicitScores(t *testing.T) {
	candidates := []plugin.Candidate{{ID: "a"}, {ID: "b"}}
	for _, tc := range []struct {
		name   string
		scores []plugin.CandidateScore
	}{
		{"zero", []plugin.CandidateScore{{CandidateID: "a", Score: 0}, {CandidateID: "b", Score: 0}}},
		{"partial", []plugin.CandidateScore{{CandidateID: "b", Score: 0.5}}},
		{"normal", []plugin.CandidateScore{{CandidateID: "a", Score: 0.25}, {CandidateID: "b", Score: 1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agg := newScoreAggregator()
			if err := agg.merge(candidates, tc.scores, 1); err != nil {
				t.Fatal(err)
			}
			if got := agg.result(candidates); !slices.Equal(got, tc.scores) {
				t.Fatalf("scores=%v, want %v", got, tc.scores)
			}
		})
	}
}
