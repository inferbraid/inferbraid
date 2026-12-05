package callerkeys

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
)

func makeEntry(ns, name, secret, subject string, entries []string, models *[]string, enabled bool, expiresAt string) syncv1.CallerKeyEntry {
	salt := []byte("0123456789abcdef")
	sum := sha256.New()
	_, _ = sum.Write(salt)
	_, _ = sum.Write([]byte(secret))
	return syncv1.CallerKeyEntry{
		Namespace:      ns,
		Name:           name,
		Revision:       "1",
		Algorithm:      "sha256",
		Salt:           hex.EncodeToString(salt),
		Hash:           hex.EncodeToString(sum.Sum(nil)),
		Subject:        subject,
		AllowedEntries: entries,
		AllowedModels:  models,
		Enabled:        enabled,
		ExpiresAt:      expiresAt,
	}
}

func TestViewLookupScopingAndExpiry(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	v := NewView()
	v.now = func() time.Time { return now }

	models := []string{"qwen-9b"}
	v.Replace(syncv1.CallerKeySnapshot{
		Version: 42,
		Keys: []syncv1.CallerKeyEntry{
			makeEntry("default", "global", "tok-global", "svc-global", nil, nil, true, ""),
			makeEntry("default", "scoped", "tok-scoped", "svc-scoped", []string{"chat"}, &models, true, now.Add(time.Hour).Format(time.RFC3339)),
			makeEntry("default", "expired", "tok-expired", "svc-exp", nil, nil, true, now.Add(-time.Minute).Format(time.RFC3339)),
			makeEntry("default", "disabled", "tok-disabled", "svc-dis", nil, nil, false, ""),
			makeEntry("other", "other-ns", "tok-other", "svc-other", nil, nil, true, ""),
		},
	})
	if v.Version() != 42 {
		t.Fatalf("version = %d, want 42", v.Version())
	}

	// Global key matches any entry in default namespace, not other namespace.
	res, ok := v.Lookup("default", "chat", "tok-global")
	if !ok || res.Subject.ID != "svc-global" || res.AllowedModels != nil {
		t.Fatalf("global lookup = (%+v, %v)", res, ok)
	}
	if _, ok := v.Lookup("default", "embeddings", "tok-global"); !ok {
		t.Fatal("global key should work on another entry in same namespace")
	}
	if _, ok := v.Lookup("other", "chat", "tok-global"); ok {
		t.Fatal("default key must not authenticate other namespace")
	}

	// Entry-scoped key only matches allowedEntries and carries allowedModels.
	res, ok = v.Lookup("default", "chat", "tok-scoped")
	if !ok || res.Subject.ID != "svc-scoped" || res.AllowedModels == nil || len(*res.AllowedModels) != 1 || (*res.AllowedModels)[0] != "qwen-9b" {
		t.Fatalf("scoped lookup = (%+v, %v)", res, ok)
	}
	if _, ok := v.Lookup("default", "embeddings", "tok-scoped"); ok {
		t.Fatal("scoped key should not match unlisted entry")
	}

	// Expired and disabled keys are rejected.
	if _, ok := v.Lookup("default", "chat", "tok-expired"); ok {
		t.Fatal("expired key must be rejected")
	}
	if _, ok := v.Lookup("default", "chat", "tok-disabled"); ok {
		t.Fatal("disabled key must be rejected")
	}

	// Replacing snapshot removes revoked key immediately.
	v.Replace(syncv1.CallerKeySnapshot{Version: 43, Keys: nil})
	if _, ok := v.Lookup("default", "chat", "tok-global"); ok {
		t.Fatal("revoked key should fail immediately after Replace")
	}
}
