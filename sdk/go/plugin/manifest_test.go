package plugin_test

import (
	"testing"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestManifestKey(t *testing.T) {
	t.Parallel()
	m := plugin.Manifest{Name: "api-key", Version: "builtin"}
	if got := m.Key(); got != "api-key@builtin" {
		t.Fatalf("Key() = %q, want api-key@builtin", got)
	}
}

func TestNewError(t *testing.T) {
	t.Parallel()
	err := plugin.NewError(plugin.KindBusinessReject, "denied", "no access")
	if err.Kind != plugin.KindBusinessReject {
		t.Fatalf("kind = %v", err.Kind)
	}
	if err.Error() == "" {
		t.Fatal("expected non-empty error string")
	}
}
