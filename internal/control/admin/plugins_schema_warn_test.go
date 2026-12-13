package admin_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestHandlePluginsWarnsAndOmitsInvalidConfigSchema(t *testing.T) {
	// slog default is process-wide; keep this test non-parallel.
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	reg := registry.New()
	factory := &mutableManifestFactory{manifest: plugin.Manifest{
		Name: "fixture-schema", Version: "builtin", Category: plugin.CategoryObserver,
		Runtime: plugin.RuntimeBuiltin, Stages: []string{plugin.StageConsumeEvents},
		ConfigSchema: `{"type":"object","properties":{},"additionalProperties":false}`,
		Labels:       map[string]string{"displayName": "Fixture Schema"},
	}}
	if err := reg.Register(factory); err != nil {
		t.Fatal(err)
	}
	factory.manifest.ConfigSchema = `{"type": "object", "properties":` // invalid JSON
	server := admin.New(nil, reg)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/plugins", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	res := httptest.NewRecorder()
	server.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("plugins status = %d body=%s", res.Code, res.Body.String())
	}
	var payload struct {
		Plugins []struct {
			Key          string `json:"key"`
			ConfigSchema any    `json:"configSchema"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Plugins) != 1 || payload.Plugins[0].Key != "fixture-schema@builtin" ||
		payload.Plugins[0].ConfigSchema != nil {
		t.Fatalf("invalid schema was not omitted: %s", res.Body.String())
	}
	output := logs.String()
	if !strings.Contains(output, "fixture-schema@builtin") ||
		!strings.Contains(output, "reason=") || !strings.Contains(output, "config schema") {
		t.Fatalf("warning lacks plugin key or failure reason: %s", output)
	}
	if strings.Contains(output, `"properties":`) {
		t.Fatalf("warning echoed the raw schema: %s", output)
	}
}
