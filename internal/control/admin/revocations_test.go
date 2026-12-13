package admin_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	controlrev "github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func TestCreateRevocationAuthorizesScopesAndIsIdempotent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openStore(t)
	authority := controlrev.NewAuthority(st)
	admin.AttachRevocationAudit(authority, st)
	server := admin.New(st, nil)
	server.Revocations = authority
	server.Tokens = map[string]admin.TokenGrant{
		"ok": {
			Subject:       "operator",
			Permissions:   map[string]bool{adminv1.PermissionRevocationCreate: true},
			ReleaseGroups: map[string]bool{"group-a": true},
			Namespaces:    map[string]bool{"default": true},
		},
		"restricted": {
			Subject:       "outsider",
			Permissions:   map[string]bool{adminv1.PermissionRevocationCreate: true},
			ReleaseGroups: map[string]bool{"other-group": true},
		},
		"no-permission": {
			Subject:     "reader",
			Permissions: map[string]bool{adminv1.PermissionReleaseRead: true},
		},
	}

	body := `{"requestId":"req-1","releaseGroup":"group-a","kind":"credential","versionId":"default/upstream@v1","cancelInFlight":true}`
	response := postRevocation(t, server, "restricted", body)
	if response.Code != http.StatusForbidden {
		t.Fatalf("restricted status = %d body=%s", response.Code, response.Body.String())
	}
	if snapshot, err := authority.Snapshot(ctx, "group-a"); err != nil || len(snapshot.Records) != 0 {
		t.Fatalf("forbidden request wrote state: %+v err=%v", snapshot, err)
	}

	response = postRevocation(t, server, "no-permission", body)
	if response.Code != http.StatusForbidden {
		t.Fatalf("missing permission status = %d", response.Code)
	}

	first := postRevocation(t, server, "ok", body)
	if first.Code != http.StatusAccepted {
		t.Fatalf("create status = %d body=%s", first.Code, first.Body.String())
	}
	var result adminv1.Revocation
	if err := json.Unmarshal(first.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.ID != "req-1" || result.Watermark != "1" {
		t.Fatalf("revocation = %+v", result)
	}
	again := postRevocation(t, server, "ok", body)
	if again.Code != http.StatusAccepted || again.Body.String() != first.Body.String() {
		t.Fatalf("idempotent response: %d %s vs %d %s",
			again.Code, again.Body.String(), first.Code, first.Body.String())
	}
	snapshot, err := authority.Snapshot(ctx, "group-a")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Watermark != 1 || len(snapshot.Records) != 1 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	if !snapshot.Records[0].CancelInFlight {
		t.Fatal("cancelInFlight was not persisted")
	}
	audits := listRevocationAudits(t, st)
	if len(audits) != 1 {
		t.Fatalf("audit objects = %d, want 1", len(audits))
	}
	var audit struct {
		Actor string `json:"actor"`
	}
	if err := json.Unmarshal(audits[0].Payload, &audit); err != nil {
		t.Fatal(err)
	}
	if audit.Actor != "operator" {
		t.Fatalf("audit actor = %q", audit.Actor)
	}

	conflict := postRevocation(t, server, "ok", strings.Replace(body, "upstream@v1", "upstream@v2", 1))
	if conflict.Code != http.StatusConflict {
		t.Fatalf("same requestId with different content status = %d", conflict.Code)
	}
}

func TestCreateRevocationRejectsNoncanonicalVersionIDs(t *testing.T) {
	st := openStore(t)
	authority := controlrev.NewAuthority(st)
	server := admin.New(st, nil)
	server.Revocations = authority
	for _, id := range []string{
		"weighted@v1", "default/weighted", "default/@v1", "default/weighted@",
		"default/nested/weighted@v1", "default/weighted@v1@alias", "default/weighted@v1 ",
	} {
		payload, err := json.Marshal(adminv1.RevocationRequest{
			RequestID: "invalid", Kind: "plugin", VersionID: id,
		})
		if err != nil {
			t.Fatal(err)
		}
		if response := postRevocation(t, server, "test-token", string(payload)); response.Code != http.StatusBadRequest {
			t.Errorf("version %q HTTP %d = %s", id, response.Code, response.Body)
		}
	}
	if snapshot, err := authority.Snapshot(t.Context(), "default"); err != nil || snapshot.Watermark != 0 {
		t.Fatalf("malformed IDs wrote a revocation: %+v, %v", snapshot, err)
	}
}

func postRevocation(t *testing.T, server *admin.Server, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/admin/v1/revocations", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	return response
}

func listRevocationAudits(t *testing.T, st store.Store) []store.Object {
	t.Helper()
	lister, ok := st.(store.Lister)
	if !ok {
		t.Fatal("store does not support listing")
	}
	objects, err := lister.List(context.Background(), store.ListFilter{
		Namespace: "_system", Kind: "revocation_audit",
	})
	if err != nil {
		t.Fatal(err)
	}
	return objects
}

func getRevocations(t *testing.T, server *admin.Server, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet,
		"/admin/v1/revocations?releaseGroup=group-a", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res := httptest.NewRecorder()
	server.Handler().ServeHTTP(res, req)
	return res
}

func TestListRevocationsReturnsSnapshotAndFiltersNamespaces(t *testing.T) {
	t.Parallel()
	st := openStore(t)
	authority := controlrev.NewAuthority(st)
	server := admin.New(st, nil)
	server.Revocations = authority
	server.Tokens = map[string]admin.TokenGrant{
		"reader": {
			Subject:       "reader",
			Permissions:   map[string]bool{adminv1.PermissionRevocationRead: true},
			ReleaseGroups: map[string]bool{"group-a": true},
		},
		"default-only": {
			Subject:     "default-only",
			Permissions: map[string]bool{adminv1.PermissionRevocationRead: true},
			Namespaces:  map[string]bool{"default": true},
		},
		"creator-only": {
			Subject:     "creator-only",
			Permissions: map[string]bool{adminv1.PermissionRevocationCreate: true},
		},
	}
	for _, record := range []struct{ requestID, versionID string }{
		{"revoke-default", "default/upstream@v1"},
		{"revoke-other", "team-b/secret@v2"},
	} {
		if _, err := authority.RevokeWithActor(t.Context(), controlrev.Request{
			RequestID: record.requestID, ReleaseGroup: "group-a",
			Kind: controlrev.KindCredential, VersionID: record.versionID,
		}, "fixture-actor"); err != nil {
			t.Fatal(err)
		}
	}

	res := getRevocations(t, server, "reader")
	if res.Code != http.StatusOK {
		t.Fatalf("list status = %d body=%s", res.Code, res.Body.String())
	}
	var list adminv1.RevocationList
	if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.ReleaseGroup != "group-a" || list.Watermark != 2 || len(list.Records) != 2 {
		t.Fatalf("snapshot = %+v", list)
	}
	versions := map[string]adminv1.RevocationRecord{}
	for _, record := range list.Records {
		versions[record.VersionID] = record
		if record.Kind != "credential" || record.Watermark == 0 || record.RevokedAt == "" {
			t.Errorf("incomplete record = %+v", record)
		}
	}
	if _, ok := versions["default/upstream@v1"]; !ok {
		t.Fatalf("default namespace record missing: %+v", list.Records)
	}
	if _, ok := versions["team-b/secret@v2"]; !ok {
		t.Fatalf("other namespace record missing: %+v", list.Records)
	}

	scoped := getRevocations(t, server, "default-only")
	if scoped.Code != http.StatusOK {
		t.Fatalf("scoped list status = %d body=%s", scoped.Code, scoped.Body.String())
	}
	var scopedList adminv1.RevocationList
	if err := json.Unmarshal(scoped.Body.Bytes(), &scopedList); err != nil {
		t.Fatal(err)
	}
	if scopedList.Watermark != 2 || len(scopedList.Records) != 1 ||
		scopedList.Records[0].VersionID != "default/upstream@v1" {
		t.Fatalf("namespace-scoped token saw foreign records: %+v", scopedList)
	}
	if got := getRevocations(t, server, "creator-only"); got.Code != http.StatusForbidden {
		t.Fatalf("creator-only token status = %d body=%s", got.Code, got.Body.String())
	}
}
