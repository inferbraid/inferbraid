package adminv1

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestCallerKeyWriteJSONPreservesUpdateIntent(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "rotation", body: `{"rotate":true}`},
		{name: "clear", body: `{"subject":"","description":"","allowedModels":null,"allowedEntries":[],"attrs":{},"expiresAt":""}`},
		{name: "deny all models", body: `{"allowedModels":[]}`},
		{name: "populated", body: `{"subject":"service","description":"owner","allowedModels":["model"],"allowedEntries":["chat"],"attrs":{"team":"one"},"expiresAt":"2099-01-01T00:00:00Z","enabled":false}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var intended map[string]any
			if err := json.Unmarshal([]byte(tt.body), &intended); err != nil {
				t.Fatal(err)
			}
			var write CallerKeyWrite
			if err := json.Unmarshal([]byte(tt.body), &write); err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(write)
			if err != nil {
				t.Fatal(err)
			}
			var actual map[string]any
			if err := json.Unmarshal(raw, &actual); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(actual, intended) {
				t.Fatalf("changed CallerKey update intent during JSON round-trip: got %s, want %s", raw, tt.body)
			}
		})
	}
}
