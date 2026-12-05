package admin_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/auth/apikey"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

type entryBody struct {
	adminv1.EntrySpec
	AuthMode string `json:"authMode,omitempty"`
}

type callerKeyRow struct {
	ID            string            `json:"id"`
	Subject       string            `json:"subject"`
	Attrs         map[string]string `json:"attrs,omitempty"`
	AllowedModels []string          `json:"allowedModels,omitempty"`
}

type entryResponse struct {
	Meta       adminv1.ResourceMeta `json:"meta"`
	Spec       adminv1.EntrySpec    `json:"spec"`
	AuthMode   string               `json:"authMode,omitempty"`
	CallerKeys []callerKeyRow       `json:"callerKeys,omitempty"`
}

func authEntrySpec() adminv1.EntrySpec {
	return adminv1.EntrySpec{
		ReleaseGroup: "local",
		Listener:     "data",
		Host:         "chat.example.test",
		PathPrefix:   "/",
		MatchMode:    "by_model",
		Protocol:     adminv1.PluginMount{Active: "openai-chat@builtin"},
	}
}

func configOf(t *testing.T, mount *adminv1.PluginMount) map[string]json.RawMessage {
	t.Helper()
	if mount == nil {
		t.Fatal("primaryAuth is nil")
	}
	var config map[string]json.RawMessage
	if err := json.Unmarshal(mount.Config, &config); err != nil {
		t.Fatal(err)
	}
	return config
}

func storedEntry(t *testing.T, server *admin.Server, name string) adminv1.Entry {
	t.Helper()
	object, err := server.Store.Snapshot(context.Background(), store.Key{
		Namespace: "default", Kind: "Entry", Name: name,
	})
	if err != nil {
		t.Fatal(err)
	}
	var entry adminv1.Entry
	if err := json.Unmarshal(object.Payload, &entry); err != nil {
		t.Fatal(err)
	}
	return entry
}

func authenticateWithStoredConfig(t *testing.T, entry adminv1.Entry, token string) plugin.AuthResult {
	t.Helper()
	instance, err := (apikey.Factory{}).Create(context.Background(), entry.Spec.PrimaryAuth.Config)
	if err != nil {
		t.Fatal(err)
	}
	result, err := instance.(plugin.Authenticator).Authenticate(context.Background(), plugin.AuthInput{
		Headers: map[string]string{"Authorization": "Bearer " + token},
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestEntryCallerKeysAreWriteOnly(t *testing.T) {
	server := admin.New(openStore(t), nil)
	handler := server.Handler()
	body := entryBody{EntrySpec: authEntrySpec(), AuthMode: "public"}
	body.PrimaryAuth = &adminv1.PluginMount{
		Active: "api-key@builtin",
		Config: json.RawMessage(`{"keys":{"caller-secret":{"subject":"alice","allowedModels":["demo"]}},"unsupported":"drop"}`),
	}
	response := requestJSON(t, handler, http.MethodPut,
		"/admin/v1/namespaces/default/entries/chat", "test-token", "", body)
	if response.Code != http.StatusOK {
		t.Fatalf("create status = %d, body=%s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "caller-secret") {
		t.Fatal("write response echoed the caller key")
	}
	var created entryResponse
	decodeResponse(t, response, &created)
	if created.AuthMode != "public" {
		t.Fatalf("authMode = %q, want public", created.AuthMode)
	}
	config := configOf(t, created.Spec.PrimaryAuth)
	if _, ok := config["keys"]; ok {
		t.Fatal("response still contains plaintext keys")
	}
	if _, ok := config["callerKeys"]; ok {
		t.Fatal("response plugin config still contains callerKeys metadata")
	}
	if _, ok := config["unsupported"]; ok {
		t.Fatal("response plugin config kept a field outside the plugin schema")
	}
	if _, ok := config["keyHashes"]; !ok {
		t.Fatal("declaration config has no hashed verification material")
	}
	metadata := created.CallerKeys
	if len(metadata) != 1 || metadata[0].Subject != "alice" || metadata[0].ID == "" {
		t.Fatalf("unexpected caller key metadata: %#v", metadata)
	}
	if len(metadata[0].AllowedModels) != 1 || metadata[0].AllowedModels[0] != "demo" {
		t.Fatalf("allowedModels metadata was lost: %#v", metadata[0].AllowedModels)
	}

	stored := storedEntry(t, server, "chat")
	if stored.AuthMode != "public" {
		t.Fatalf("stored authMode = %q, want public", stored.AuthMode)
	}
	if strings.Contains(string(stored.Spec.PrimaryAuth.Config), "caller-secret") {
		t.Fatal("stored declaration contains the caller key")
	}
	config = configOf(t, stored.Spec.PrimaryAuth)
	if _, ok := config["unsupported"]; ok {
		t.Fatal("stored declaration kept a field outside the plugin schema")
	}
	if _, ok := config["keyHashes"]; !ok {
		t.Fatal("stored declaration has no hashed verification material")
	}
	result := authenticateWithStoredConfig(t, stored, "caller-secret")
	if result.Rejected || result.Subject.ID != "alice" {
		t.Fatalf("stored hash cannot verify the caller key: %+v", result)
	}

	got := requestJSON(t, handler, http.MethodGet,
		"/admin/v1/namespaces/default/entries/chat", "test-token", "", nil)
	if got.Code != http.StatusOK || strings.Contains(got.Body.String(), "caller-secret") {
		t.Fatalf("GET status = %d, body=%s", got.Code, got.Body.String())
	}
	var read entryResponse
	decodeResponse(t, got, &read)
	readConfig := configOf(t, read.Spec.PrimaryAuth)
	if _, ok := readConfig["callerKeys"]; ok {
		t.Fatal("GET config still contains callerKeys metadata")
	}
	if _, ok := readConfig["keyHashes"]; ok {
		t.Fatal("GET config still contains verification material")
	}
	if len(read.CallerKeys) != 1 || read.CallerKeys[0].ID == "" {
		t.Fatalf("GET lost caller key metadata: %#v", read.CallerKeys)
	}

	snapshot := requestJSON(t, handler, http.MethodGet, "/admin/v1/snapshot", "test-token", "", nil)
	if snapshot.Code != http.StatusOK || strings.Contains(snapshot.Body.String(), "caller-secret") {
		t.Fatalf("snapshot status = %d, body=%s", snapshot.Code, snapshot.Body.String())
	}
	var snap struct {
		Resources struct {
			Entries []entryResponse `json:"entries"`
		} `json:"resources"`
	}
	decodeResponse(t, snapshot, &snap)
	if len(snap.Resources.Entries) != 1 || len(snap.Resources.Entries[0].CallerKeys) != 1 {
		t.Fatalf("snapshot has no non-sensitive caller key metadata: %#v", snap.Resources.Entries)
	}
	if _, ok := configOf(t, snap.Resources.Entries[0].Spec.PrimaryAuth)["callerKeys"]; ok {
		t.Fatal("snapshot config still contains callerKeys metadata")
	}
}

func TestEntryEditKeepsAndRotatesCallerKeys(t *testing.T) {
	server := admin.New(openStore(t), nil)
	handler := server.Handler()
	const path = "/admin/v1/namespaces/default/entries/chat"
	body := entryBody{EntrySpec: authEntrySpec(), AuthMode: "public"}
	body.PrimaryAuth = &adminv1.PluginMount{
		Active: "api-key@builtin",
		Config: json.RawMessage(`{"keys":{"caller-secret":"alice"}}`),
	}
	created := requestJSON(t, handler, http.MethodPut, path, "test-token", "", body)
	if created.Code != http.StatusOK {
		t.Fatalf("create status = %d, body=%s", created.Code, created.Body.String())
	}
	var state entryResponse
	decodeResponse(t, created, &state)
	if len(state.CallerKeys) != 1 || state.CallerKeys[0].ID == "" {
		t.Fatalf("caller key metadata = %#v", state.CallerKeys)
	}
	id := state.CallerKeys[0].ID

	// Ordinary edit: blank secret keeps the stored binding and updates grants.
	body = entryBody{
		EntrySpec: state.Spec,
		AuthMode:  "public",
	}
	body.PrimaryAuth = &adminv1.PluginMount{
		Active: "api-key@builtin",
		Config: json.RawMessage(`{"callerKeys":[{"id":"` + id + `","subject":"alice","allowedModels":["updated"]}]}`),
	}
	edited := requestJSON(t, handler, http.MethodPut, path, "test-token", state.Meta.Revision, body)
	if edited.Code != http.StatusOK {
		t.Fatalf("edit status = %d, body=%s", edited.Code, edited.Body.String())
	}
	decodeResponse(t, edited, &state)
	stored := storedEntry(t, server, "chat")
	result := authenticateWithStoredConfig(t, stored, "caller-secret")
	if result.Rejected || result.AllowedModels == nil || (*result.AllowedModels)[0] != "updated" {
		t.Fatalf("edit changed the binding: %+v", result)
	}

	// Rotation: a new secret creates a new id and invalidates the old key.
	body = entryBody{EntrySpec: state.Spec, AuthMode: "public"}
	body.PrimaryAuth = &adminv1.PluginMount{
		Active: "api-key@builtin",
		Config: json.RawMessage(`{"callerKeys":[{"id":"` + id + `","subject":"alice","secret":"rotated-secret","allowedModels":["updated"]}]}`),
	}
	rotated := requestJSON(t, handler, http.MethodPut, path, "test-token", state.Meta.Revision, body)
	if rotated.Code != http.StatusOK {
		t.Fatalf("rotate status = %d, body=%s", rotated.Code, rotated.Body.String())
	}
	if strings.Contains(rotated.Body.String(), "rotated-secret") {
		t.Fatal("rotation response echoed the new key")
	}
	stored = storedEntry(t, server, "chat")
	if result := authenticateWithStoredConfig(t, stored, "caller-secret"); !result.Rejected {
		t.Fatal("old key still verifies after rotation")
	}
	if result := authenticateWithStoredConfig(t, stored, "rotated-secret"); result.Rejected || result.Subject.ID != "alice" {
		t.Fatalf("rotated key was rejected: %+v", result)
	}
	var rotatedState entryResponse
	decodeResponse(t, rotated, &rotatedState)
	if len(rotatedState.CallerKeys) != 1 {
		t.Fatalf("rotated metadata = %#v", rotatedState.CallerKeys)
	}
	if rotatedState.CallerKeys[0].ID == id {
		t.Fatal("rotation reused the previous binding id")
	}
}

func TestEntryAuthModeValidation(t *testing.T) {
	server := admin.New(openStore(t), nil)
	handler := server.Handler()

	for _, tt := range []struct {
		name   string
		entry  string
		body   entryBody
		status int
	}{
		{"public requires auth", "missing-auth", entryBody{EntrySpec: authEntrySpec(), AuthMode: "public"}, http.StatusBadRequest},
		{"unknown mode", "unknown-mode", entryBody{EntrySpec: authEntrySpec(), AuthMode: "internal"}, http.StatusBadRequest},
		{"trusted anonymous", "trusted-anon", func() entryBody {
			spec := authEntrySpec()
			spec.Host = "internal.example.test"
			return entryBody{EntrySpec: spec, AuthMode: "trusted"}
		}(), http.StatusOK},
		{"trusted with auth pipeline and no primary auth", "trusted-conflict", func() entryBody {
			spec := authEntrySpec()
			spec.AuthPipeline = []adminv1.PluginMount{{Active: "api-key@builtin"}}
			return entryBody{EntrySpec: spec, AuthMode: "trusted"}
		}(), http.StatusBadRequest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			target := "/admin/v1/namespaces/default/entries/" + tt.entry
			response := requestJSON(t, handler, http.MethodPut, target, "test-token", "", tt.body)
			if response.Code != tt.status {
				t.Fatalf("status = %d, want %d; body=%s", response.Code, tt.status, response.Body.String())
			}
		})
	}

	admin.SetStrictEntryAuth(true)
	defer admin.SetStrictEntryAuth(false)
	missing := requestJSON(t, handler, http.MethodPut,
		"/admin/v1/namespaces/default/entries/strict", "test-token", "", entryBody{EntrySpec: authEntrySpec()})
	if missing.Code != http.StatusBadRequest {
		t.Fatalf("strict mode accepted a missing authMode: %d %s", missing.Code, missing.Body.String())
	}
	explicit := entryBody{EntrySpec: authEntrySpec(), AuthMode: "public"}
	explicit.PrimaryAuth = &adminv1.PluginMount{
		Active: "api-key@builtin",
		Config: json.RawMessage(`{"keys":{"caller-secret":"alice"}}`),
	}
	created := requestJSON(t, handler, http.MethodPut,
		"/admin/v1/namespaces/default/entries/strict", "test-token", "", explicit)
	if created.Code != http.StatusOK {
		t.Fatalf("strict mode rejected explicit public entry: %d %s", created.Code, created.Body.String())
	}
}
