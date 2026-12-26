package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/registry"
)

func TestCatalogRequiresExplicitTrustMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog")
	if err := os.WriteFile(path, []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, opt := range []ServeOptions{{PluginCatalogFile: path}, {PluginCatalogFile: path, PluginTrustFile: path, DevelopmentPlugins: true}} {
		if err := registerExternalPlugins(registry.New(), opt); err == nil {
			t.Fatal("ambiguous trust mode")
		}
	}
	if err := Serve(t.Context(), ServeOptions{Production: true, DevelopmentPlugins: true}); err == nil {
		t.Fatal("production allowed unsigned plugins")
	}
}
