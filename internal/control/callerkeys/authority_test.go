package callerkeys

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	dpcallerkeys "github.com/inferbraid/inferbraid/internal/dataplane/callerkeys"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func TestAuthorityLifecycleAndHotPublish(t *testing.T) {
	st, err := sqlite.Open(t.TempDir() + "/keys.db")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer func() { _ = st.Close(context.Background()) }()

	auth := NewAuthority(st)
	var published []syncv1.CallerKeySnapshot
	auth.AddPublisher(func(snap syncv1.CallerKeySnapshot, _ time.Time) {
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
	if !created.Spec.Enabled || created.Spec.KeyPrefix == "" || created.Meta.Revision == "" {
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

func TestAuthorityCallerKeyWritePresence(t *testing.T) {
	st, err := sqlite.Open(t.TempDir() + "/keys.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	auth := NewAuthority(st)
	view := dpcallerkeys.NewView()
	auth.AddPublisher(view.Replace)
	put := func(revision, raw string) adminv1.CallerKeyWriteResponse {
		t.Helper()
		var input adminv1.CallerKeyWrite
		if err := json.Unmarshal([]byte(raw), &input); err != nil {
			t.Fatal(err)
		}
		out, err := auth.Put(t.Context(), "default", "key", input, revision, adminv1.Source{})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	created := put("", `{"subject":"service","description":"owner","allowedEntries":["chat"],"allowedModels":["model"],"attrs":{"team":"one"},"expiresAt":"2099-01-01T00:00:00Z"}`)
	rotated := put(created.Meta.Revision, `{"rotate":true}`)
	want := created.Spec
	want.KeyPrefix = rotated.Spec.KeyPrefix
	if !reflect.DeepEqual(rotated.Spec, want) {
		t.Fatalf("rotation changed metadata: got %+v, want %+v", rotated.Spec, want)
	}
	if _, ok := view.Lookup("default", "chat", created.Secret); ok {
		t.Fatal("rotation must invalidate the old secret")
	}
	if _, ok := view.Lookup("default", "other-entry", rotated.Secret); ok {
		t.Fatal("rotation must preserve entry restrictions")
	}
	res, ok := view.Lookup("default", "chat", rotated.Secret)
	if !ok || res.Subject.ID != "service" || res.Attrs["team"] != "one" ||
		res.AllowedModels == nil || !reflect.DeepEqual(*res.AllowedModels, []string{"model"}) {
		t.Fatalf("rotation changed caller authorization: (%+v, %v)", res, ok)
	}

	denied := put(rotated.Meta.Revision, `{"allowedModels":[]}`)
	if denied.Spec.AllowedModels == nil || len(*denied.Spec.AllowedModels) != 0 {
		t.Fatal("empty model list must deny all models")
	}
	invalid := adminv1.CallerKeyWrite{AllowedEntries: []string{" "}}
	if _, err := auth.Put(t.Context(), "default", "key", invalid, denied.Meta.Revision, adminv1.Source{}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid entry restriction should be rejected, got %v", err)
	}
	cleared := put(denied.Meta.Revision, `{"subject":"","description":"","allowedModels":null,"allowedEntries":[],"attrs":{},"expiresAt":""}`)
	if cleared.Spec.Subject != "key" || cleared.Spec.Description != "" || cleared.Spec.AllowedModels != nil ||
		len(cleared.Spec.AllowedEntries) != 0 || len(cleared.Spec.Attrs) != 0 || cleared.Spec.ExpiresAt != "" {
		t.Fatalf("explicit clear did not remove restrictions: %+v", cleared.Spec)
	}
}

func TestSnapshotGenerationIsDurableAndMatchesCommittedKeys(t *testing.T) {
	path := t.TempDir() + "/keys.db"
	open := func() *sqlite.Store {
		t.Helper()
		st, err := sqlite.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close(context.Background()) })
		return st
	}
	snapshot := func(auth *Authority) syncv1.CallerKeySnapshot {
		t.Helper()
		snap, err := auth.Snapshot(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return snap
	}

	// A store from an older binary has key records but no generation marker.
	st := open()
	salt, hash, err := hashSecret("legacy-fixture")
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(storedRecord{
		CallerKey: adminv1.CallerKey{
			Meta: adminv1.ResourceMeta{Namespace: "default", Name: "legacy", Revision: "1"},
			Spec: adminv1.CallerKeySpec{Subject: "legacy", Enabled: true},
		},
		Algorithm: "sha256", Salt: salt, Hash: hash,
	})
	if err != nil {
		t.Fatal(err)
	}
	key := store.Key{Namespace: "default", Kind: StoreKind, Name: "legacy"}
	if err := st.Txn(t.Context(), func(tx store.Txn) error {
		return tx.Put(t.Context(), store.Object{Key: key, Revision: "1", Payload: payload}, "")
	}); err != nil {
		t.Fatal(err)
	}
	authority := NewAuthority(st)
	reader := NewAuthority(open())
	before := snapshot(reader)
	if before.Generation == 0 || len(before.Keys) != 1 {
		t.Fatalf("existing key must be included in the baseline generation: %+v", before)
	}

	const creates = 12
	results := make(chan error, creates)
	writers := []*Authority{authority, NewAuthority(open())}
	for i := range creates {
		go func() {
			_, err := writers[i%len(writers)].Put(t.Context(), "default", fmt.Sprintf("key-%02d", i), adminv1.CallerKeyWrite{}, "", adminv1.Source{})
			results <- err
		}()
	}
	last := before.Generation
	for remaining := creates; remaining > 0; remaining-- {
		current := snapshot(reader)
		expectedGeneration := before.Generation - 1 // the legacy key already existed at baseline
		for range current.Keys {
			expectedGeneration++
		}
		if current.Generation < last || current.Generation != expectedGeneration {
			t.Fatalf("generation and keys are not from one committed state: generation=%d keys=%d", current.Generation, len(current.Keys))
		}
		last = current.Generation
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	after := snapshot(NewAuthority(open()))
	if after.Generation != before.Generation+creates || len(after.Keys) != 1+creates {
		t.Fatalf("reopened authority did not recover committed state: generation=%d keys=%d", after.Generation, len(after.Keys))
	}

	if err := authority.Delete(t.Context(), key.Namespace, key.Name, "invalid"); !errors.Is(err, ErrPreconditionMismatch) {
		t.Fatalf("failed deletion: %v", err)
	}
	if got := snapshot(reader).Generation; got != after.Generation {
		t.Fatalf("failed deletion advanced generation: got %d, want %d", got, after.Generation)
	}
	if err := authority.Delete(t.Context(), key.Namespace, key.Name, "1"); err != nil {
		t.Fatal(err)
	}
	final := snapshot(reader)
	if final.Generation != after.Generation+1 || len(final.Keys) != creates {
		t.Fatalf("committed deletion did not advance generation: generation=%d keys=%d", final.Generation, len(final.Keys))
	}
}

func TestDelayedPublisherNeverRevertsCallerKeyView(t *testing.T) {
	st, err := sqlite.Open(t.TempDir() + "/keys.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	auth := NewAuthority(st)
	created, err := auth.Put(t.Context(), "default", "key", adminv1.CallerKeyWrite{}, "", adminv1.Source{})
	if err != nil {
		t.Fatal(err)
	}
	view := dpcallerkeys.NewView()
	blocked := make(chan struct{})
	releaseDelayed := make(chan struct{})
	t.Cleanup(func() { close(releaseDelayed) })
	auth.AddPublisher(func(snapshot syncv1.CallerKeySnapshot, checkedAt time.Time) {
		if len(snapshot.Keys) > 0 {
			close(blocked)
			<-releaseDelayed
		}
		view.Replace(snapshot, checkedAt)
	})
	done := make(chan error, 1)
	go func() {
		_, err := auth.Put(t.Context(), "default", "key", adminv1.CallerKeyWrite{Description: "updated"}, created.Meta.Revision, adminv1.Source{})
		done <- err
	}()
	select {
	case <-blocked:
	case err := <-done:
		t.Fatalf("first publication did not run: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("first publication did not reach callback")
	}
	current, err := auth.Get(t.Context(), "default", "key")
	if err != nil {
		t.Fatal(err)
	}
	if err := auth.Delete(t.Context(), "default", "key", current.Meta.Revision); err != nil {
		t.Fatal(err)
	}
	releaseDelayed <- struct{}{}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, ok := view.Lookup("default", "chat", created.Secret); ok {
		t.Fatal("delayed publication must not replace the current revoked view")
	}
}

func TestCommittedMutationPublishesDespiteRequestCancellation(t *testing.T) {
	st, err := sqlite.Open(t.TempDir() + "/keys.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	auth := NewAuthority(cancelAfterCommitStore{Store: st, cancel: cancel})
	var published syncv1.CallerKeySnapshot
	auth.AddPublisher(func(snapshot syncv1.CallerKeySnapshot, _ time.Time) { published = snapshot })
	if _, err := auth.Put(ctx, "default", "key", adminv1.CallerKeyWrite{}, "", adminv1.Source{}); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() == nil || published.Generation <= initialGeneration || len(published.Keys) != 1 {
		t.Fatalf("committed change was not published after cancellation: generation=%d keys=%d", published.Generation, len(published.Keys))
	}
}

type cancelAfterCommitStore struct {
	*sqlite.Store
	cancel context.CancelFunc
}

func TestCallerKeyRevisionDoesNotRepeatAfterRecreate(t *testing.T) {
	st, err := sqlite.Open(t.TempDir() + "/keys.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	ctx := t.Context()
	auth := NewAuthority(st)
	write := adminv1.CallerKeyWrite{}
	first, err := auth.Put(ctx, "default", "example", write, "", adminv1.Source{})
	if err != nil {
		t.Fatal(err)
	}
	if err := auth.Delete(ctx, "default", "example", first.Meta.Revision); err != nil {
		t.Fatal(err)
	}
	created, err := NewAuthority(st).Put(ctx, "default", "example", write, "", adminv1.Source{})
	if err != nil {
		t.Fatal(err)
	}
	if created.Meta.Revision == first.Meta.Revision || created.Meta.UID == first.Meta.UID {
		t.Fatal("a recreated key must have a new revision and UID")
	}
	if _, err := auth.Put(ctx, "default", "example", write, first.Meta.Revision, adminv1.Source{}); !errors.Is(err, ErrPreconditionMismatch) {
		t.Fatalf("PUT with previous revision returned %v, want a precondition mismatch", err)
	}
	if err := auth.Delete(ctx, "default", "example", first.Meta.Revision); !errors.Is(err, ErrPreconditionMismatch) {
		t.Fatalf("DELETE with previous revision returned %v, want a precondition mismatch", err)
	}
}

func (s cancelAfterCommitStore) Txn(ctx context.Context, fn func(store.Txn) error) error {
	if err := s.Store.Txn(ctx, fn); err != nil {
		return err
	}
	s.cancel()
	return nil
}
