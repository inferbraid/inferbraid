package main

import (
	"encoding/json"
	"slices"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
)

func TestDescribe(t *testing.T) {
	got, err := (picker{}).Describe(t.Context(), &pluginv1.DescribeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if got.GetName() != "demo-pick" || got.GetVersion() != "v1" ||
		got.GetImplementationId() != "example/l2-pick-grpc/1" ||
		got.GetCategory() != "l2" || got.GetRuntime() != "grpc" ||
		got.GetContractVersion() != "inferbraid.plugin.v1" ||
		got.GetCarrierVersion() != "inferbraid.plugin.v1" ||
		!slices.Equal(got.GetStages(), []string{"Pick"}) {
		t.Fatalf("unexpected plugin identity: %v", got)
	}
}

func TestValidateConfig(t *testing.T) {
	for _, tt := range []struct {
		name, input string
		valid       bool
	}{
		{name: "empty defaults to single", input: "", valid: true},
		{name: "empty object defaults to single", input: `{}`, valid: true},
		{name: "single with fallback", input: `{"mode":"single","fallbackId":"first"}`, valid: true},
		{name: "private role key", input: `{"mode":"prefill-decode","engineProtocol":"mock-pd/v1","roleAttr":"private"}`},
		{name: "private role label", input: `{"mode":"prefill-decode","engineProtocol":"mock-pd/v1","decodeRole":"private"}`},
		{name: "prefill-decode role mode", input: `{"mode":"prefill-decode","engineProtocol":"mock-pd/v1"}`, valid: true},
		{name: "prefill-decode explicit ids", input: `{"mode":"prefill-decode","engineProtocol":"mock-pd/v1","prefillId":"pre-1","decodeId":"dec-1"}`, valid: true},
		{name: "unknown mode", input: `{"mode":"unknown"}`},
		{name: "single rejects engineProtocol", input: `{"mode":"single","engineProtocol":"mock-pd/v1"}`},
		{name: "pd missing engineProtocol", input: `{"mode":"prefill-decode"}`},
		{name: "pd identical ids", input: `{"mode":"prefill-decode","engineProtocol":"mock-pd/v1","prefillId":"same","decodeId":"same"}`},
		{name: "unknown field", input: `{"mode":"single","unexpected":true}`},
		{name: "trailing value", input: `{}{}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := (picker{}).ValidateConfig(t.Context(), &pluginv1.ValidateConfigRequest{Config: []byte(tt.input)})
			if err != nil {
				t.Fatal(err)
			}
			if got.GetOk() != tt.valid || (!tt.valid && got.GetReason() == "") {
				t.Fatalf("ValidateConfig(%s) = %v, want valid=%v", tt.input, got, tt.valid)
			}
		})
	}
}

func TestPickSingleUsesAggregatedScoresAndFallback(t *testing.T) {
	server := picker{}
	candidates := []*pluginv1.Candidate{
		{Id: "first", Generation: "1"},
		{Id: "preferred", Generation: "1"},
	}

	out, err := server.Pick(t.Context(), &pluginv1.L2DecisionRequest{
		Config:     []byte(`{"mode":"single","fallbackId":"first"}`),
		Candidates: candidates,
		AggregatedScores: []*pluginv1.CandidateScore{
			{CandidateId: "first", Score: 0.2},
			{CandidateId: "preferred", Score: 0.9},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.GetCandidateId() != "preferred" || out.GetPlanType() != "" || len(out.GetExecutionPlan()) != 0 {
		t.Fatalf("Pick with scores = %+v, want candidate preferred with default plan", out)
	}

	fallbackOut, err := server.Pick(t.Context(), &pluginv1.L2DecisionRequest{
		Config:     []byte(`{"mode":"single","fallbackId":"preferred"}`),
		Candidates: candidates,
	})
	if err != nil {
		t.Fatal(err)
	}
	if fallbackOut.GetCandidateId() != "preferred" {
		t.Fatalf("Pick fallback = %q, want preferred", fallbackOut.GetCandidateId())
	}
}

func TestPickPrefillDecodeBuildsVersionedPlanFromRolesAndScores(t *testing.T) {
	server := picker{}
	out, err := server.Pick(t.Context(), &pluginv1.L2DecisionRequest{
		PoolId: "pool-pd",
		Config: []byte(`{"mode":"prefill-decode","engineProtocol":"mock-pd/v1"}`),
		Candidates: []*pluginv1.Candidate{
			{Id: "pre-a", Generation: "g-pa", Attrs: map[string]string{"pd_role": "prefill"}},
			{Id: "pre-b", Generation: "g-pb", Attrs: map[string]string{"pd_role": "prefill"}},
			{Id: "dec-a", Generation: "g-da", Attrs: map[string]string{"pd_role": "decode"}},
			{Id: "dec-b", Generation: "g-db", Attrs: map[string]string{"pd_role": "decode"}},
		},
		AggregatedScores: []*pluginv1.CandidateScore{
			{CandidateId: "pre-a", Score: 0.3},
			{CandidateId: "pre-b", Score: 0.8},
			{CandidateId: "dec-a", Score: 0.9},
			{CandidateId: "dec-b", Score: 0.4},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.GetCandidateId() != "dec-a" {
		t.Fatalf("CandidateId = %q, want dec-a", out.GetCandidateId())
	}
	if out.GetPlanType() != "prefill-decode/v1" || out.GetPlanVersion() != "prefill-decode/v1" {
		t.Fatalf("plan type/version = %q / %q", out.GetPlanType(), out.GetPlanVersion())
	}

	var decoded prefillDecodePlan
	if err := json.Unmarshal(out.GetExecutionPlan(), &decoded); err != nil {
		t.Fatalf("unmarshal execution plan: %v", err)
	}
	if decoded.SchemaVersion != "prefill-decode/v1" || decoded.PoolID != "pool-pd" ||
		decoded.Prefill.Role != "prefill" || decoded.Prefill.EndpointID != "pre-b" || decoded.Prefill.Generation != "g-pb" ||
		decoded.Decode.Role != "decode" || decoded.Decode.EndpointID != "dec-a" || decoded.Decode.Generation != "g-da" ||
		decoded.Handoff.EngineProtocol != "mock-pd/v1" {
		t.Fatalf("unexpected execution plan: %+v", decoded)
	}
}

func TestPickRejectsMissingCandidatesOrRoles(t *testing.T) {
	server := picker{}
	if _, err := server.Pick(t.Context(), &pluginv1.L2DecisionRequest{}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("empty candidates error = %v, want FailedPrecondition", err)
	}
	if _, err := server.Pick(t.Context(), &pluginv1.L2DecisionRequest{
		PoolId: "pool-pd",
		Config: []byte(`{"mode":"prefill-decode","engineProtocol":"mock-pd/v1"}`),
		Candidates: []*pluginv1.Candidate{
			{Id: "pre-a", Generation: "1", Attrs: map[string]string{"pd_role": "prefill"}},
		},
	}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("missing decode candidate error = %v, want FailedPrecondition", err)
	}
	if _, err := server.Pick(t.Context(), &pluginv1.L2DecisionRequest{
		Config:     []byte(`{"mode":"bad"}`),
		Candidates: []*pluginv1.Candidate{{Id: "first", Generation: "1"}},
	}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("invalid config error = %v, want InvalidArgument", err)
	}
}
