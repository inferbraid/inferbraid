package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/pipeline"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
)

func TestDataPlaneRejectsUnwiredResponsesRuntime(t *testing.T) {
	t.Parallel()

	runtime := &dataPlaneRuntime{runner: pipeline.New()}
	loadCredentials := func(context.Context, planv1.Plan) (map[string]transport.Credential, error) {
		return nil, errors.New("unexpected credential load")
	}
	for _, tt := range []struct {
		name string
		plan planv1.Plan
	}{
		{"operation", planv1.Plan{AuthorizedRoutes: []planv1.AuthorizedRoute{{OperationID: "openai.responses"}}}},
		{"adapter", planv1.Plan{Stages: []planv1.Stage{{Category: "protocol", PluginName: "openai-responses"}}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := runtime.prepareRuntime(t.Context(), tt.plan, loadCredentials, false)
			if err == nil || !strings.Contains(err.Error(), "Responses") {
				t.Fatalf("prepare error = %v, want explicit Responses rejection", err)
			}
		})
	}
}
