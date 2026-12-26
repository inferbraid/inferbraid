package admin_test

import (
	"encoding/json"
	"net/http"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
)

func TestSnapshotRespectsNamespaceGrant(t *testing.T) {
	server := admin.New(openStore(t), nil)
	handler := server.Handler()
	server.Tokens["scoped-reader"] = admin.TokenGrant{
		Subject:     "scoped-reader",
		Permissions: map[string]bool{adminv1.PermissionSnapshotRead: true, adminv1.PermissionEntryRead: true},
		Namespaces:  map[string]bool{"allowed": true, "denied": false},
	}
	server.Tokens["empty-scope-reader"] = admin.TokenGrant{
		Subject:     "empty-scope-reader",
		Permissions: map[string]bool{adminv1.PermissionSnapshotRead: true, adminv1.PermissionEntryRead: true},
		Namespaces:  map[string]bool{"": true, "denied": false},
	}
	server.Tokens["unprivileged-reader"] = admin.TokenGrant{
		Subject:     "unprivileged-reader",
		Permissions: map[string]bool{adminv1.PermissionEntryRead: true},
	}
	spec := adminv1.EntrySpec{
		ReleaseGroup: "local", Listener: "data", Host: "chat.example.test",
		PathPrefix: "/", MatchMode: "by_model", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"},
	}
	for _, ns := range []string{"allowed", "denied", "unlisted"} {
		response := requestJSON(t, handler, http.MethodPut,
			"/admin/v1/namespaces/"+ns+"/entries/chat", "test-token", "", spec)
		if response.Code != http.StatusOK {
			t.Fatalf("create entry in %s: %d %s", ns, response.Code, response.Body)
		}
	}
	const path = "/admin/v1/snapshot"
	for _, tt := range []struct {
		token string
		want  int
	}{
		{"", http.StatusUnauthorized},
		{"unprivileged-reader", http.StatusForbidden},
		{"scoped-reader", http.StatusOK},
		{"empty-scope-reader", http.StatusOK},
		{"test-token", http.StatusOK},
	} {
		response := requestJSON(t, handler, http.MethodGet, path, tt.token, "", nil)
		if response.Code != tt.want {
			t.Fatalf("snapshot with %q: got %d, want %d", tt.token, response.Code, tt.want)
		}
		if response.Code != http.StatusOK {
			continue
		}
		var snapshot adminv1.Snapshot
		decodeResponse(t, response, &snapshot)
		var resources struct {
			Entries []adminv1.Entry `json:"entries"`
		}
		if err := json.Unmarshal(snapshot.Resources, &resources); err != nil {
			t.Fatal(err)
		}
		switch tt.token {
		case "empty-scope-reader":
			if resources.Entries == nil || len(resources.Entries) != 0 {
				t.Fatal("snapshot must return an empty array when no namespace is authorized")
			}
		case "scoped-reader":
			if len(resources.Entries) != 1 || resources.Entries[0].Meta.Namespace != "allowed" {
				t.Fatal("snapshot did not restrict entries to the authorized namespace")
			}
		case "test-token":
			if len(resources.Entries) != 3 {
				t.Fatalf("unrestricted snapshot entries = %d, want 3", len(resources.Entries))
			}
		}
		if snapshot.Redacted {
			t.Fatal("snapshot must not claim that declaration content is redacted")
		}
	}
}
