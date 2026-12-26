package admin_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	api "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func TestA3PluginProtection(t *testing.T) {
	s := admin.New(openStore(t), registry.New())
	const prefix = "/admin/v1/namespaces/default/"
	const plugin = prefix + "plugins/demo/versions/v1"
	rev := putRevision(t, s.Handler(), plugin, json.RawMessage(`{"version":"v1","permissions":["read"]}`))
	putRevision(t, s.Handler(), prefix+"entries/chat", json.RawMessage(`{"protocol":{"active":"demo@v1"}}`))
	s.Tokens["partial"] = admin.TokenGrant{Subject: "partial", Permissions: map[string]bool{api.PermissionPluginRead: true, api.PermissionReleaseRead: true}}
	for _, token := range []string{"partial", "test-token"} {
		res := requestJSON(t, s.Handler(), "GET", plugin+"/impact?releaseGroup=default", token, "", nil)
		if token == "partial" {
			if res.Code != 403 || strings.Contains(res.Body.String(), "chat") {
				t.Fatal(res.Code, res.Body)
			}
			continue
		}
		if res.Code != 200 || !strings.Contains(res.Body.String(), `"inUse":true`) || !strings.Contains(res.Body.String(), "chat") {
			t.Fatal(res.Code, res.Body)
		}
	}
	if res := requestJSON(t, s.Handler(), "DELETE", plugin, "test-token", rev, nil); res.Code != 409 {
		t.Fatal(res.Code, res.Body)
	}
}

func TestA3RejectSensitiveMount(t *testing.T) {
	s := admin.New(openStore(t), registry.New())
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	defer slog.SetDefault(old)
	const path = "/admin/v1/namespaces/default/entries/unsafe"
	for _, body := range []string{
		`{"protocol":{"active":"missing@v1","config":{"data":"MARKER"}}}`,
		`{"primaryAuth":{"active":"jwt@builtin","config":{"hmacSecret":"MARKER"}}}`,
		`{"observerPlugins":[{"active":"telemetry@builtin","config":{"queueSize":"MARKER"}}]}`,
		`{"protocol":{"active":"openai-chat@builtin","config":{"modelAliases":{"$ref":"MARKER"}}}}`,
	} {
		res := requestJSON(t, s.Handler(), "PUT", path, "test-token", "", json.RawMessage(body))
		if res.Code != 400 || strings.Contains(res.Body.String(), "MARKER") {
			t.Fatal(res.Code, res.Body)
		}
		if got := requestJSON(t, s.Handler(), "GET", path, "test-token", "", nil); got.Code != 404 {
			t.Fatal(got.Code, got.Body)
		}
	}
	for _, url := range []string{"/admin/v1/snapshot", "/admin/v1/namespaces/default/plugins/missing/versions/v1/impact?releaseGroup=default"} {
		got := requestJSON(t, s.Handler(), "GET", url, "test-token", "", nil)
		if got.Code != 200 || strings.Contains(got.Body.String(), "MARKER") {
			t.Fatal(got.Code, got.Body)
		}
	}
	rows, err := s.Store.(store.Lister).List(t.Context(), store.ListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if bytes.Contains(row.Payload, []byte("MARKER")) {
			t.Fatal("marker persisted")
		}
	}
	if strings.Contains(logs.String(), "MARKER") {
		t.Fatal("marker logged")
	}
}
