package discovery

import (
	"context"
	"errors"
	"testing"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func TestReleaseBindingFenceSharesTransactionWithAcceptance(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })
	authority := NewAuthority(st, Options{})
	key := BindingKey{Namespace: "default", PoolUID: "pool-one", BindingID: "binding"}
	if err := authority.CreateBinding(ctx, key, Definition{Source: "service"}); err != nil {
		t.Fatal(err)
	}
	candidate := planv1.Plan{ReleaseGroup: "green", Pools: []planv1.BackendPool{
		{Namespace: key.Namespace, UID: key.PoolUID, DiscoveryBindingID: key.BindingID},
	}}
	cancelSubmission := errors.New("fixture: candidate not accepted")
	if err := st.Txn(ctx, func(tx store.Txn) error {
		if err := FenceReleaseBindings(ctx, tx, candidate); err != nil {
			return err
		}
		return cancelSubmission
	}); !errors.Is(err, cancelSubmission) {
		t.Fatalf("rejected candidate = %v", err)
	}
	grant := AdminGrant{Subject: "writer", ReleaseGroups: map[string]bool{"blue": true}}
	scoped := context.WithValue(ctx, adminGrantKey{}, grant)
	if _, err := authority.HandoffWriter(scoped, key, HandoffWriterRequest{WriterID: "writer"}); err != nil {
		t.Fatalf("rejected submission changed the fence: %v", err)
	}
	if err := st.Txn(ctx, func(tx store.Txn) error {
		return FenceReleaseBindings(ctx, tx, candidate)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := authority.ReplaceInventory(scoped, key, ReplaceInventoryRequest{
		WriterGeneration: 1, Version: 1, Endpoints: []Endpoint{},
	}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("mutation using superseded scope = %v", err)
	}
	snapshot, err := authority.Snapshot(ctx, key)
	if err != nil || snapshot.Inventory.Version != 0 {
		t.Fatalf("inventory after rejected mutation = %+v, error: %v", snapshot.Inventory, err)
	}
}
