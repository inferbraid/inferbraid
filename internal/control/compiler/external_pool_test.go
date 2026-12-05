package compiler_test

import (
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/compiler"
)

func TestCompileRejectsLegacyExternalEndpointCount(t *testing.T) {
	for _, tt := range []struct {
		name      string
		endpoints []adminv1.Endpoint
	}{
		{name: "zero"},
		{name: "multiple", endpoints: []adminv1.Endpoint{
			{ID: "one", Address: "https://one.example.test", Selectable: true},
			{ID: "two", Address: "https://two.example.test", Selectable: false},
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			in := staticChatInput()
			in.Pools[0].Spec.Kind = "external"
			in.Pools[0].Spec.StaticEndpoints = tt.endpoints
			plan, issues := compiler.New().Compile(t.Context(), in)
			if plan.Digest != "" {
				t.Fatal("invalid external pool compiled")
			}
			for _, issue := range issues {
				if issue.FieldPath == "spec.staticEndpoints" && issue.Code == compiler.IssueInvalidEndpoint {
					return
				}
			}
			t.Fatalf("compile issues = %+v, want invalid endpoint count", issues)
		})
	}
}
