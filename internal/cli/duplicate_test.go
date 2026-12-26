package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestApplyRejectsDuplicateBeforeTypedDecode(t *testing.T) {
	file := filepath.Join(t.TempDir(), "spec.json")
	for kind, raw := range map[string]string{
		"entry": `{"protocol":{"config":{},"\u0063onfig":{"x":1}}}`,
		"route": `{"l1Pipeline":{"match":[{"config":{},"Config":{}}]}}`,
		"pool":  `{"protocol":{"config":{},"Config":{"x":1}}}`,
	} {
		if err := os.WriteFile(file, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := runApply(t.Context(), nil, applyFlags{resource: kind, name: "example", entryID: "entry", routeKey: "model", specFile: file})
		if err == nil || !strings.Contains(err.Error(), "duplicate JSON") {
			t.Fatalf("apply %s: %v", kind, err)
		}
	}
}
