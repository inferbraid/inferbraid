package admin_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	controlrev "github.com/inferbraid/inferbraid/internal/control/revocations"
)

func newRevocationAuditServer(t *testing.T) (*admin.Server, *controlrev.Authority) {
	t.Helper()
	st := openStore(t)
	authority := controlrev.NewAuthority(st)
	admin.AttachRevocationAudit(authority, st)
	server := admin.New(st, nil)
	server.Revocations = authority
	server.Tokens = map[string]admin.TokenGrant{
		"operator": {
			Subject:     "operator",
			Permissions: map[string]bool{adminv1.PermissionRevocationCreate: true, adminv1.PermissionRevocationRead: true},
			Namespaces:  map[string]bool{"default": true},
		},
		"auditor": {
			Subject:     "auditor",
			Permissions: map[string]bool{adminv1.PermissionRevocationCreate: true, adminv1.PermissionRevocationRead: true},
		},
		"default-only": {
			Subject:     "default-only",
			Permissions: map[string]bool{adminv1.PermissionRevocationRead: true},
			Namespaces:  map[string]bool{"default": true},
		},
	}
	return server, authority
}

func TestCreateRevocationPersistsReasonAndAuthorizedActor(t *testing.T) {
	t.Parallel()
	server, authority := newRevocationAuditServer(t)
	body := `{"requestId":"req-audit","releaseGroup":"group-a","kind":"credential",` +
		`"versionId":"default/upstream@v1","reason":"key rotated","createdBy":"forged-actor"}`
	first := postRevocation(t, server, "operator", body)
	if first.Code != http.StatusAccepted {
		t.Fatalf("create status = %d body=%s", first.Code, first.Body.String())
	}
	if strings.Contains(first.Body.String(), "forged-actor") || strings.Contains(first.Body.String(), "key rotated") {
		t.Fatalf("create response echoed audit context: %s", first.Body.String())
	}

	audits := listRevocationAudits(t, server.Store)
	if len(audits) != 1 {
		t.Fatalf("audit objects = %d, want 1", len(audits))
	}
	var audit struct {
		Actor      string `json:"actor"`
		Reason     string `json:"reason"`
		RequestID  string `json:"requestId"`
		VersionID  string `json:"versionId"`
		CreatedBy  string `json:"createdBy"`
		SecretHint string `json:"secret"`
	}
	if err := json.Unmarshal(audits[0].Payload, &audit); err != nil {
		t.Fatal(err)
	}
	if audit.Actor != "operator" || audit.Reason != "key rotated" ||
		audit.RequestID != "req-audit" || audit.VersionID != "default/upstream@v1" ||
		audit.CreatedBy != "" || audit.SecretHint != "" {
		t.Fatalf("audit fact = %+v (%s)", audit, audits[0].Payload)
	}

	res := getRevocations(t, server, "auditor")
	if res.Code != http.StatusOK {
		t.Fatalf("list status = %d body=%s", res.Code, res.Body.String())
	}
	var list adminv1.RevocationList
	if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Records) != 1 {
		t.Fatalf("records = %+v", list.Records)
	}
	record := list.Records[0]
	if record.CreatedBy != "operator" || record.Reason != "key rotated" ||
		record.CreatedAt == "" || record.CreatedAt != record.RevokedAt {
		t.Fatalf("record = %+v", record)
	}
	if strings.Contains(res.Body.String(), "forged-actor") || strings.Contains(res.Body.String(), "sk-plaintext") {
		t.Fatalf("list leaked a forged actor or credential material: %s", res.Body.String())
	}

	// A replay by another subject with another reason stays idempotent and
	// must not rewrite the original audit fact.
	replay := `{"requestId":"req-audit","releaseGroup":"group-a","kind":"credential",` +
		`"versionId":"default/upstream@v1","reason":"second reason"}`
	again := postRevocation(t, server, "auditor", replay)
	if again.Code != http.StatusAccepted || again.Body.String() != first.Body.String() {
		t.Fatalf("idempotent replay: %d %s vs %d %s",
			again.Code, again.Body.String(), first.Code, first.Body.String())
	}
	snapshot, err := authority.Snapshot(context.Background(), "group-a")
	if err != nil || snapshot.Watermark != 1 || len(snapshot.Records) != 1 {
		t.Fatalf("snapshot = %+v err=%v", snapshot, err)
	}
	audits = listRevocationAudits(t, server.Store)
	if len(audits) != 1 {
		t.Fatalf("replay created another audit fact: %d", len(audits))
	}
	if err := json.Unmarshal(audits[0].Payload, &audit); err != nil {
		t.Fatal(err)
	}
	if audit.Actor != "operator" || audit.Reason != "key rotated" {
		t.Fatalf("replay rewrote audit fact: %+v", audit)
	}
}

func TestRevocationReasonIsBoundedAndNamespaceScoped(t *testing.T) {
	t.Parallel()
	server, authority := newRevocationAuditServer(t)
	const foreignReason = "team-b-only-reason"
	if _, err := authority.RevokeWithActor(t.Context(), controlrev.Request{
		RequestID: "req-foreign", ReleaseGroup: "group-a",
		Kind: controlrev.KindCredential, VersionID: "team-b/secret@v2",
		Reason: foreignReason,
	}, "operator"); err != nil {
		t.Fatal(err)
	}

	own := `{"requestId":"req-own","releaseGroup":"group-a","kind":"credential",` +
		`"versionId":"default/upstream@v1","reason":"default reason"}`
	if res := postRevocation(t, server, "operator", own); res.Code != http.StatusAccepted {
		t.Fatalf("own create status = %d body=%s", res.Code, res.Body.String())
	}
	scoped := getRevocations(t, server, "default-only")
	if scoped.Code != http.StatusOK {
		t.Fatalf("scoped status = %d body=%s", scoped.Code, scoped.Body.String())
	}
	if strings.Contains(scoped.Body.String(), foreignReason) || strings.Contains(scoped.Body.String(), "team-b/secret@v2") {
		t.Fatalf("namespace-scoped response leaked another namespace: %s", scoped.Body.String())
	}
	var list adminv1.RevocationList
	if err := json.Unmarshal(scoped.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Watermark != 2 || len(list.Records) != 1 || list.Records[0].Reason != "default reason" {
		t.Fatalf("scoped list = %+v", list)
	}

	oversized := `{"requestId":"req-too-long","releaseGroup":"group-a","kind":"credential",` +
		`"versionId":"default/upstream@v1","reason":"` + strings.Repeat("x", 513) + `"}`
	if res := postRevocation(t, server, "operator", oversized); res.Code != http.StatusBadRequest {
		t.Fatalf("oversized reason status = %d body=%s", res.Code, res.Body.String())
	}
	snapshot, err := authority.Snapshot(context.Background(), "group-a")
	if err != nil || snapshot.Watermark != 2 {
		t.Fatalf("oversized reason wrote state: %+v err=%v", snapshot, err)
	}
}
