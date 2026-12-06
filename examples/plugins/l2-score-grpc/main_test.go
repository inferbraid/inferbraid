package main

import (
	"maps"
	"slices"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
)

func TestDescribe(t *testing.T) {
	got, err := (scorer{}).Describe(t.Context(), &pluginv1.DescribeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if got.GetName() != "demo-score" || got.GetVersion() != "v1" ||
		got.GetImplementationId() != "example/l2-score-grpc/1" ||
		got.GetCategory() != "l2" || got.GetRuntime() != "grpc" ||
		got.GetContractVersion() != "inferbraid.plugin.v1" ||
		!slices.Equal(got.GetStages(), []string{"Score"}) {
		t.Fatalf("unexpected plugin identity: %v", got)
	}
}

func TestValidateConfig(t *testing.T) {
	for _, tt := range []struct {
		name, input string
		valid       bool
	}{
		{name: "preferred", input: `{"preferredId":"preferred"}`, valid: true},
		{name: "missing", input: `{}`},
		{name: "whitespace", input: `{"preferredId":" "}`},
		{name: "wrong type", input: `{"preferredId":1}`},
		{name: "unknown field", input: `{"preferredId":"preferred","unexpected":true}`},
		{name: "trailing value", input: `{"preferredId":"preferred"} {}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := (scorer{}).ValidateConfig(t.Context(), &pluginv1.ValidateConfigRequest{Config: []byte(tt.input)})
			if err != nil {
				t.Fatal(err)
			}
			if got.GetOk() != tt.valid || (!tt.valid && got.GetReason() == "") {
				t.Fatalf("ValidateConfig(%s) = %v, want valid=%v", tt.input, got, tt.valid)
			}
		})
	}
}

func TestScoreUsesMountConfigAndOnlyScoresCandidates(t *testing.T) {
	server := scorer{}
	for _, tt := range []struct {
		name, config string
		first, other float64
	}{
		{name: "preferred", config: `{"preferredId":"preferred"}`, other: 1},
		{name: "first", config: `{"preferredId":"first"}`, first: 1},
		{name: "absent", config: `{"preferredId":"gone"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out, err := server.Score(t.Context(), &pluginv1.L2DecisionRequest{
				Config:     []byte(tt.config),
				Candidates: []*pluginv1.Candidate{{Id: "first"}, {Id: "preferred"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]float64{}
			for _, score := range out.GetScores() {
				got[score.GetCandidateId()] = score.GetScore()
			}
			want := map[string]float64{"first": tt.first, "preferred": tt.other}
			if len(out.GetScores()) != len(want) || !maps.Equal(got, want) {
				t.Fatalf("Score(%s) = %v, want %v", tt.config, out.GetScores(), want)
			}
		})
	}
}

func TestScoreRejectsMissingConfig(t *testing.T) {
	_, err := (scorer{}).Score(t.Context(), &pluginv1.L2DecisionRequest{})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("Score without config = %v, want InvalidArgument", err)
	}
}
