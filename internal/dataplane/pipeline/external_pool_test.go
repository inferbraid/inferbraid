package pipeline_test

import (
	"errors"
	"testing"

	"github.com/inferbraid/inferbraid/internal/dataplane/pipeline"
)

func TestLocalDecisionDoesNotSilentlySelectFromMultipleExternalEndpoints(t *testing.T) {
	p := decisionPlan()
	p.Stages = nil
	pool := &p.Pools[0]
	pool.Kind = "external"
	endpoint := pool.StaticEndpoints[0]
	disabled := endpoint
	disabled.ID = "disabled"
	disabled.Selectable = false
	pool.StaticEndpoints = append(pool.StaticEndpoints, disabled)
	runner := pipeline.New()
	_, err := runner.Decide(t.Context(), pipeline.DecisionRequest{
		Plan: p, Entry: p.EntryMatches[0], Route: p.AuthorizedRoutes[0],
	})
	fault, ok := errors.AsType[*pipeline.Fault](err)
	if !ok || fault.Class != "invalid_external_pool" {
		t.Fatalf("local decision error = %v, want invalid external topology", err)
	}
	if runner.RecheckPoolEndpoint(p.ReleaseGroup, *pool, endpoint.ID, endpoint.Generation, endpoint.Address) {
		t.Fatal("pre-send authorization accepted the first endpoint in an invalid pool")
	}
}
