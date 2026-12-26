package app

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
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

func TestExternalDraftPolicy(t *testing.T) {
	const schema = `{"type":"object","additionalProperties":false,"properties":{"preferredId":{"type":"string"},"api-key":{"type":"string"}},"required":["preferredId"]}`
	scope := registry.MountScope{Namespace: "default", ReleaseGroup: "default", Resource: "pool/p", MountID: "p-score", Stage: "Score"}
	for _, tc := range []struct {
		name, policy, raw, config string
		want                      int
	}{
		{"approved", "deny", schema, `{"preferredId":"local","weight":1,"optional":false}`, 200},
		{"unsigned-no-binding", "", schema, `{"preferredId":"local"}`, 400},
		{"missing-schema", "", "", `{"preferredId":"local"}`, 400},
		{"open-schema", "deny", `{"type":"object"}`, `{"preferredId":"local"}`, 400},
		{"invalid-type", "deny", schema, `{"preferredId":123}`, 400},
		{"secret", "deny", schema, `{"preferredId":"local","api-key":"MARKER"}`, 400},
		{"bad-weight", "deny", schema, `{"preferredId":"local","weight":5}`, 400},
		{"resource", "deny", schema, `{"preferredId":"local"}`, 400},
		{"namespace", "deny", schema, `{"preferredId":"local"}`, 400},
		{"group", "deny", schema, `{"preferredId":"local"}`, 400},
		{"mount", "deny", schema, `{"preferredId":"local"}`, 400},
		{"unknown-policy", "allow", schema, `{"preferredId":"local"}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			grant := scope
			switch tc.name {
			case "resource":
				grant.Resource = "pool/q"
			case "namespace":
				grant.Namespace = "other"
			case "group":
				grant.ReleaseGroup = "other"
			case "mount":
				grant.MountID = "other"
			}
			cfg := externalPluginConfig{Name: "score", Version: "v1", ImplementationID: "example/score/1", Category: "l2", Stages: []string{"Score"}, Socket: "/tmp/unused.sock", ConfigSchema: json.RawMessage(tc.raw), SensitivePolicy: tc.policy}
			if tc.policy != "" {
				cfg.ConfigScopes = []registry.MountScope{grant}
			}
			raw, err := json.Marshal([]externalPluginConfig{cfg})
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "catalog")
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			reg := registry.New()
			err = registerExternalPlugins(reg, ServeOptions{DevelopmentPlugins: true, PluginCatalogFile: path})
			if tc.want == 0 {
				if err == nil {
					t.Fatal("accepted unsafe policy")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			st, err := sqlite.Open(filepath.Join(t.TempDir(), "draft.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = st.Close(t.Context()) }()
			s := admin.New(st, reg)
			for _, method := range []string{"PUT", "GET"} {
				req := httptest.NewRequestWithContext(t.Context(), method, "/admin/v1/namespaces/default/pools/p", strings.NewReader(`{"l2Pipeline":{"score":[{"active":"score@v1","config":`+tc.config+`}]}}`))
				req.Header.Set("Authorization", "Bearer test-token")
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, req)
				want := tc.want
				if method == "GET" && want != 200 {
					want = 404
				}
				if w.Code != want || strings.Contains(w.Body.String(), "MARKER") {
					t.Fatalf("%s got %d want %d or marker exposed", method, w.Code, want)
				}
			}
		})
	}
}
