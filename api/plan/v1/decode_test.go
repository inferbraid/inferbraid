package planv1_test

import (
	"strings"
	"testing"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
)

func TestDecodeJSONRejectsUnknownPlanFieldsButKeepsPluginConfig(t *testing.T) {
	t.Parallel()
	const valid = `{"schemaVersion":"plan/v1","stages":[{"config":{"pluginDefined":123}}]}`
	decoded, err := planv1.DecodeJSON([]byte(valid))
	if err != nil || len(decoded.Stages) != 1 || string(decoded.Stages[0].Config) != `{"pluginDefined":123}` {
		t.Fatalf("valid versioned payload: plan=%+v err=%v", decoded, err)
	}
	for _, tt := range []struct {
		name string
		json string
		want string
	}{
		{"top level field", `{"schemaVersion":"plan/v1","futureMode":true}`, "futureMode"},
		{"stage field", `{"schemaVersion":"plan/v1","stages":[{"futureMode":true}]}`, "futureMode"},
		{"stage aliases", `{"stages":[{"config":{},"Config":{}}]}`, "duplicate JSON"},
		{"trailing payload", valid + `{}`, "trailing"},
		{"null", `null`, "object"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := planv1.DecodeJSON([]byte(tt.json))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("decode err=%v, want %q", err, tt.want)
			}
		})
	}
}
