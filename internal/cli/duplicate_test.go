package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestApplyRejectsDuplicateBeforeTypedDecode(t *testing.T) {
	file := filepath.Join(t.TempDir(), "spec.json")
	if err := os.WriteFile(file, []byte(`{"protocol":{"config":{},"\u0063onfig":{"x":1}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"entry", "pool", "route"} {
		_, err := runApply(t.Context(), nil, applyFlags{resource: kind, name: "example", entryID: "entry", routeKey: "model", specFile: file})
		if err == nil || !strings.Contains(err.Error(), "duplicate JSON") {
			t.Fatalf("apply %s: %v", kind, err)
		}
	}
}
