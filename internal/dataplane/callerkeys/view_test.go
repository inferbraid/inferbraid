package callerkeys

import (
	"crypto/sha256"
	"encoding/hex"
	"sync"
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

func keySnapshot(generation uint64, keys ...syncv1.CallerKeyEntry) syncv1.CallerKeySnapshot {
	return syncv1.CallerKeySnapshot{Generation: generation, Version: syncv1.CallerKeyContentVersion(keys), Keys: keys}
}

func TestViewLookupScopingAndExpiry(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	v := NewView()
	v.now = func() time.Time { return now }

	models := []string{"qwen-9b"}
	snapshot := keySnapshot(1,
		makeEntry("default", "global", "tok-global", "svc-global", nil, nil, true, ""),
		makeEntry("default", "scoped", "tok-scoped", "svc-scoped", []string{"chat"}, &models, true, now.Add(time.Hour).Format(time.RFC3339)),
		makeEntry("default", "expired", "tok-expired", "svc-exp", nil, nil, true, now.Add(-time.Minute).Format(time.RFC3339)),
		makeEntry("default", "disabled", "tok-disabled", "svc-dis", nil, nil, false, ""),
		makeEntry("other", "other-ns", "tok-other", "svc-other", nil, nil, true, ""),
	)
	v.Replace(snapshot, now)
	if v.Version() != snapshot.Version {
		t.Fatalf("version = %d, want %d", v.Version(), snapshot.Version)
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
	v.Replace(keySnapshot(2), now)
	if _, ok := v.Lookup("default", "chat", "tok-global"); ok {
		t.Fatal("revoked key should fail immediately after Replace")
	}
}

func TestViewOrdersSnapshotsIndependentlyOfContentVersion(t *testing.T) {
	v := NewView()
	now := time.Now()
	key := makeEntry("default", "example", "fixture-key", "service", nil, nil, true, "")
	legacy := keySnapshot(0, key)
	v.Replace(legacy, now)
	if _, ok := v.Lookup("default", "chat", "fixture-key"); ok {
		t.Fatal("legacy snapshot must never establish an ordered view")
	}

	var wg sync.WaitGroup
	for generation := uint64(1); generation <= 64; generation++ {
		wg.Go(func() {
			keys := []syncv1.CallerKeyEntry{key}
			if generation == 64 {
				keys = nil
			}
			v.Replace(keySnapshot(generation, keys...), now)
		})
	}
	wg.Wait()
	v.Replace(legacy, now)
	v.Replace(keySnapshot(64, key), now)
	if version, generation := v.Versions(); version != 1 || generation != 64 {
		t.Fatalf("view = (%d, %d), want content version 1 at generation 64", version, generation)
	}
	if _, ok := v.Lookup("default", "chat", "fixture-key"); ok {
		t.Fatal("the latest authoritative view must remain installed")
	}
}

func TestViewFreshnessRequiresMatchingAuthoritativeProof(t *testing.T) {
	now := time.Now()
	v := NewView()
	v.now = func() time.Time { return now }
	key := makeEntry("default", "example", "fixture-key", "service", nil, nil, true, "")
	snapshot := keySnapshot(2, key)
	checkedAt := now
	v.Replace(snapshot, checkedAt)
	isAuthorized := func() bool {
		_, ok := v.Lookup("default", "chat", "fixture-key")
		return ok
	}
	now = now.Add(MaxFreshness)
	if isAuthorized() || v.Fresh() {
		t.Fatal("a view without a successful recent check must fail closed")
	}
	v.Confirm(snapshot.Version, snapshot.Generation, checkedAt)
	if isAuthorized() {
		t.Fatal("a delayed proof cannot renew the view")
	}
	v.Confirm(snapshot.Version, snapshot.Generation-1, now)
	if isAuthorized() {
		t.Fatal("an older cursor cannot renew the view")
	}
	v.Confirm(snapshot.Version, snapshot.Generation, now)
	if !isAuthorized() {
		t.Fatal("a current unchanged proof should renew the view")
	}
	now = now.Add(time.Millisecond)
	v.Confirm(keySnapshot(snapshot.Generation).Version, snapshot.Generation, now)
	now = now.Add(time.Millisecond)
	v.Confirm(snapshot.Version, snapshot.Generation, now)
	if isAuthorized() {
		t.Fatal("a conflicting generation remains quarantined")
	}
	if version, generation := v.Versions(); version != snapshot.Version || generation != snapshot.Generation {
		t.Fatalf("invalidation reset the monotonic cursor: (%d, %d)", version, generation)
	}
	v.Replace(keySnapshot(snapshot.Generation+1, key), now)
	if !isAuthorized() {
		t.Fatal("a consistent newer authoritative snapshot should recover")
	}
}
