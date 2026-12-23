package release_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

// Interleave a competing commit immediately before the first group insert.
// A missing row cannot be locked by SELECT FOR UPDATE in PostgreSQL.
type helloStore struct {
	*memStore
	attempts  int
	active    bool
	commitErr error
	beforePut func() error
}

type helloTxn struct {
	store.Txn
	beforePut func() error
}

func (tx helloTxn) Put(ctx context.Context, obj store.Object, expected string) error {
	if err := tx.beforePut(); err != nil {
		return err
	}
	return tx.Txn.Put(ctx, obj, expected)
}

func (s *helloStore) Txn(ctx context.Context, fn func(store.Txn) error) error {
	if s.active {
		return errors.New("retried inside failed transaction")
	}
	s.active = true
	defer func() { s.active = false }()
	s.attempts++
	staged := &memStore{objects: maps.Clone(s.objects)}
	if err := staged.Txn(ctx, func(tx store.Txn) error { return fn(helloTxn{tx, s.beforePut}) }); err != nil {
		return err
	}
	if s.commitErr != nil {
		return s.commitErr
	}
	s.objects = staged.objects
	return nil
}

func helloFor(id string) syncv1.Hello {
	return syncv1.Hello{InstanceID: id, Capabilities: []string{"cap-" + id}, SyncVersions: []string{"sync/v1"}}
}

func TestConcurrentFirstHelloPreservesWinner(t *testing.T) {
	ctx := t.Context()
	s := &helloStore{memStore: newMemStore()}
	first := release.NewCoordinator("default", s.memStore, nil)
	second := release.NewCoordinator("default", s, nil)
	s.beforePut = func() error {
		if s.attempts > 1 {
			return nil
		}
		ack, nack, err := first.HandleHello(ctx, helloFor("dp-1"))
		if err != nil || nack != nil || ack.SessionGeneration != "1" {
			t.Fatalf("first hello: %+v %+v %v", ack, nack, err)
		}
		return fmt.Errorf("insert failed: %w", store.ErrConflict)
	}
	ack, nack, err := second.HandleHello(ctx, helloFor("dp-2"))
	if err != nil || nack != nil || ack.SessionGeneration != "2" || s.attempts != 2 {
		t.Fatalf("second hello: %+v %+v %v attempts=%d", ack, nack, err, s.attempts)
	}
	members := release.NewCoordinator("default", s.memStore, nil).Snapshot().Members
	if len(members) != 2 || members["dp-1"].SessionGeneration != "1" || members["dp-2"].SessionGeneration != "2" {
		t.Fatalf("members: %+v", members)
	}
	for id, m := range members {
		if m.InstanceID != id || !slices.Equal(m.Capabilities, []string{"cap-" + id}) {
			t.Fatalf("identity mismatch: %s %+v", id, m)
		}
	}
}

func TestHelloRetryBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name     string
		existing bool
		failure  error
		attempts int
	}{
		{"persistent conflict", false, store.ErrConflict, 2},
		{"existing group", true, store.ErrConflict, 1},
		{"unavailable", false, errors.New("store offline"), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &helloStore{memStore: newMemStore(), beforePut: func() error { return tc.failure }}
			if tc.existing {
				if _, _, err := release.NewCoordinator("default", s.memStore, nil).HandleHello(t.Context(), helloFor("dp-1")); err != nil {
					t.Fatal(err)
				}
			}
			ack, _, err := release.NewCoordinator("default", s, nil).HandleHello(t.Context(), helloFor("dp-2"))
			if !errors.Is(err, tc.failure) || s.attempts != tc.attempts || ack.SessionGeneration != "" {
				t.Fatalf("ack=%+v err=%v attempts=%d", ack, err, s.attempts)
			}
		})
	}
}

func TestHelloCanceledDuringCreationConflict(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := &helloStore{memStore: newMemStore(), beforePut: func() error { cancel(); return store.ErrConflict }}
	ack, _, err := release.NewCoordinator("default", s, nil).HandleHello(ctx, helloFor("dp-2"))
	if !errors.Is(err, store.ErrConflict) || s.attempts != 1 || ack.SessionGeneration != "" {
		t.Fatalf("ack=%+v err=%v attempts=%d", ack, err, s.attempts)
	}
}

func TestHelloConflictAfterInsertIsNotRetried(t *testing.T) {
	s := &helloStore{memStore: newMemStore(), beforePut: func() error { return nil }, commitErr: store.ErrConflict}
	c := release.NewCoordinator("default", s, nil)
	ack, _, err := c.HandleHello(t.Context(), helloFor("dp"))
	if !errors.Is(err, store.ErrConflict) || s.attempts != 1 || ack.SessionGeneration != "" || len(c.Snapshot().Members) != 0 || len(s.objects) != 0 {
		t.Fatalf("commit conflict leaked state or retried: ack=%+v err=%v attempts=%d", ack, err, s.attempts)
	}
}

func TestHelloExistingGroupWithZeroStateRevision(t *testing.T) {
	s := &helloStore{memStore: newMemStore(), beforePut: func() error { return store.ErrConflict }}
	key := store.Key{Namespace: "_system", Kind: "release_group_state", Name: "default"}
	s.objects[key] = store.Object{Key: key, Revision: "legacy", Payload: []byte(`{"releaseGroup":"default"}`)}
	ack, _, err := release.NewCoordinator("default", s, nil).HandleHello(t.Context(), helloFor("dp"))
	if !errors.Is(err, store.ErrConflict) || s.attempts != 1 || ack.SessionGeneration != "" {
		t.Fatalf("existing row retried: ack=%+v err=%v attempts=%d", ack, err, s.attempts)
	}
}

func TestHelloRetryPreservesSecondFailure(t *testing.T) {
	s := &helloStore{memStore: newMemStore()}
	offline := errors.New("store offline after first conflict")
	s.beforePut = func() error {
		if s.attempts == 1 {
			if _, _, err := release.NewCoordinator("default", s.memStore, nil).HandleHello(t.Context(), helloFor("winner")); err != nil {
				t.Fatal(err)
			}
			return store.ErrConflict
		}
		return offline
	}
	ack, _, err := release.NewCoordinator("default", s, nil).HandleHello(t.Context(), helloFor("loser"))
	members := release.NewCoordinator("default", s.memStore, nil).Snapshot().Members
	if !errors.Is(err, offline) || s.attempts != 2 || ack.SessionGeneration != "" || len(members) != 1 || members["winner"].SessionGeneration != "1" {
		t.Fatalf("ack=%+v err=%v attempts=%d members=%+v", ack, err, s.attempts, members)
	}
}
