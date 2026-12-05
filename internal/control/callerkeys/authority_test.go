package callerkeys

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
)

func TestAuthorityLifecycleAndHotPublish(t *testing.T) {
	st, err := sqlite.Open(t.TempDir() + "/keys.db")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer func() { _ = st.Close(context.Background()) }()

	auth := NewAuthority(st)
	var published []syncv1.CallerKeySnapshot
	auth.AddPublisher(func(snap syncv1.CallerKeySnapshot) {
		published = append(published, snap)
	})

	ctx := t.Context()
	src := adminv1.Source{Kind: "admin", ExternalID: "tester"}
	models := []string{"gpt-4o"}

	// 1. Create with omitted subject defaults subject to key name and generates a random secret once.
	created, err := auth.Put(ctx, "default", "team-a", adminv1.CallerKeyWrite{
		AllowedModels:  &models,
		AllowedEntries: []string{"chat"},
		Description:    "primary key",
	}, "", src)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if created.Spec.Subject != "team-a" {
		t.Fatalf("default subject = %q, want team-a", created.Spec.Subject)
	}
	if !strings.HasPrefix(created.Secret, "ib-key-") {
		t.Fatalf("expected generated ib-key-* secret, got %q", created.Secret)
	}
	if !created.Spec.Enabled || created.Spec.KeyPrefix == "" || created.Meta.Revision != "1" {
		t.Fatalf("unexpected created metadata: %+v", created.CallerKey)
	}
	if len(published) != 1 || len(published[0].Keys) != 1 {
		t.Fatalf("expected 1 published snapshot with 1 key, got %+v", published)
	}

	// Duplicate create without If-Match must fail with precondition mismatch.
	if _, err := auth.Put(ctx, "default", "team-a", adminv1.CallerKeyWrite{Subject: "dup"}, "", src); !errors.Is(err, ErrPreconditionMismatch) {
		t.Fatalf("duplicate create err = %v, want ErrPreconditionMismatch", err)
	}

	// 2. Metadata edit preserves hash and does not return secret.
	updated, err := auth.Put(ctx, "default", "team-a", adminv1.CallerKeyWrite{
		Subject:     "team-a-renamed",
		Description: "updated",
		ExpiresAt:   time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
	}, created.Meta.Revision, src)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if updated.Secret != "" {
		t.Fatalf("metadata edit should not return secret, got %q", updated.Secret)
	}
	if updated.Spec.KeyPrefix != created.Spec.KeyPrefix {
		t.Fatalf("key prefix changed on metadata edit: %q vs %q", updated.Spec.KeyPrefix, created.Spec.KeyPrefix)
	}
	if published[len(published)-1].Keys[0].Hash != published[0].Keys[0].Hash {
		t.Fatal("hash changed on metadata-only edit")
	}

	// 3. Rotate generates a new secret and updates hash.
	rotated, err := auth.Put(ctx, "default", "team-a", adminv1.CallerKeyWrite{
		Subject: "team-a-renamed",
		Rotate:  true,
	}, updated.Meta.Revision, src)
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}
	if rotated.Secret == "" || rotated.Secret == created.Secret {
		t.Fatalf("rotate did not generate a fresh secret: %q", rotated.Secret)
	}
	if published[len(published)-1].Keys[0].Hash == published[0].Keys[0].Hash {
		t.Fatal("hash did not change after rotate")
	}

	// 4. Disable removes key from active data-plane snapshot immediately.
	disabledFlag := false
	disabled, err := auth.Put(ctx, "default", "team-a", adminv1.CallerKeyWrite{
		Subject: "team-a-renamed",
		Enabled: &disabledFlag,
	}, rotated.Meta.Revision, src)
	if err != nil {
		t.Fatalf("disable: %v", err)
	}
	if disabled.Spec.Enabled {
		t.Fatal("expected enabled=false")
	}
	if len(published[len(published)-1].Keys) != 0 {
		t.Fatalf("disabled key still in active snapshot: %+v", published[len(published)-1].Keys)
	}

	// 5. RedactPayload strips hash and salt.
	raw, err := json.Marshal(storedRecord{
		CallerKey: disabled.CallerKey,
		Algorithm: "sha256",
		Salt:      "deadbeef",
		Hash:      "cafebabe",
	})
	if err != nil {
		t.Fatal(err)
	}
	redacted, ok := RedactPayload(raw)
	if !ok {
		t.Fatal("RedactPayload returned false")
	}
	if strings.Contains(string(redacted), "deadbeef") || strings.Contains(string(redacted), "cafebabe") {
		t.Fatalf("RedactPayload leaked hash material: %s", redacted)
	}

	// 6. Delete removes key and publishes updated snapshot.
	if err := auth.Delete(ctx, "default", "team-a", disabled.Meta.Revision); err != nil {
		t.Fatalf("delete: %v", err)
	}
	items, err := auth.List(ctx, "default")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("expected 0 keys after delete, got %d", len(items))
	}
}
