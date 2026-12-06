package sqlite_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func TestPutGetCAS(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "test.db")
	s, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })

	ctx := context.Background()
	key := store.Key{Namespace: "default", Kind: "entry", Name: "e1"}
	err = s.Txn(ctx, func(tx store.Txn) error {
		return tx.Put(ctx, store.Object{Key: key, Revision: "1", Payload: []byte(`{"a":1}`)}, "")
	})
	if err != nil {
		t.Fatal(err)
	}
	obj, err := s.Snapshot(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if obj.Revision != "1" {
		t.Fatalf("revision = %s", obj.Revision)
	}
	err = s.Txn(ctx, func(tx store.Txn) error {
		return tx.Put(ctx, store.Object{Key: key, Revision: "2", Payload: []byte(`{"a":2}`)}, "bad")
	})
	if !errors.Is(err, store.ErrConflict) {
		t.Fatalf("want conflict, got %v", err)
	}
}

func TestCompetingSQLiteWritersReadAfterPreviousCommit(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "writers.db")
	first, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close(t.Context()) })
	second, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close(t.Context()) })

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	key := store.Key{Namespace: "default", Kind: "Entry", Name: "competing"}
	done := make(chan error, 1)
	var premature bool
	err = first.Txn(ctx, func(tx store.Txn) error {
		if err := tx.Put(ctx, store.Object{Key: key, Revision: "1", Payload: []byte("{}")}, ""); err != nil {
			return err
		}
		go func() {
			done <- second.Txn(ctx, func(tx store.Txn) error {
				current, err := tx.Get(ctx, key)
				if err != nil {
					return err
				}
				return tx.Put(ctx, store.Object{Key: key, Revision: "2", Payload: current.Payload}, current.Revision)
			})
		}()
		select {
		case <-done:
			premature = true
		case <-time.After(30 * time.Millisecond):
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if premature {
		t.Fatal("competing transaction returned before the first writer committed")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got, err := first.Snapshot(ctx, key); err != nil || got.Revision != "2" {
		t.Fatalf("committed revision = %q, err = %v", got.Revision, err)
	}
}

func TestOpenTreatsPathAsFileName(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "store ?#%.db")
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(t.Context()) })
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("database was not created at its literal path: %v", err)
	}
}

func TestImmutableDeclarationAndPlanSurviveReopen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "authoritative.db")

	s, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	decl := sqlite.DeclarationVersion{
		Namespace: "default",
		Kind:      "Entry",
		Name:      "main",
		Revision:  "decl-1",
		Payload:   []byte(`{"pathPrefix":"/v1"}`),
	}
	plan := sqlite.ImmutablePlan{
		ReleaseGroup: "default",
		Revision:     "rev-1",
		Digest:       "sha256:one",
		Payload:      []byte(`{"revision":"rev-1"}`),
	}
	if err := s.PutDeclarationVersion(ctx, decl); err != nil {
		t.Fatal(err)
	}
	if err := s.PutImmutablePlan(ctx, plan); err != nil {
		t.Fatal(err)
	}
	if err := s.PutDeclarationVersion(ctx, decl); err != nil {
		t.Fatalf("idempotent declaration write: %v", err)
	}
	if err := s.Close(ctx); err != nil {
		t.Fatal(err)
	}

	s, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(ctx) })
	gotDecl, err := s.DeclarationVersion(ctx, decl.Namespace, decl.Kind, decl.Name, decl.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotDecl.Payload, decl.Payload) {
		t.Fatalf("declaration payload = %s", gotDecl.Payload)
	}
	gotPlan, err := s.ImmutablePlan(ctx, plan.ReleaseGroup, plan.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if gotPlan.Digest != plan.Digest || !bytes.Equal(gotPlan.Payload, plan.Payload) {
		t.Fatalf("plan = %+v", gotPlan)
	}

	conflict := plan
	conflict.Payload = []byte(`{"revision":"different"}`)
	if err := s.PutImmutablePlan(ctx, conflict); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("want immutable conflict, got %v", err)
	}
}
