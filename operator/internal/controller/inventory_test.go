package controller

import (
	"context"
	"errors"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/operator/adminclient"
)

type inventoryAdmin struct {
	AdminMirror
	inventory                      adminclient.ReleaseInventory
	readErr, lookupErr, writeErr   error
	inventoryReads, lookups, posts int
	release                        adminv1.Release
	request                        adminclient.InventoryReleaseRequest
}

func (a *inventoryAdmin) GetReleaseInventory(context.Context, string) (adminclient.ReleaseInventory, error) {
	a.inventoryReads++
	return a.inventory, a.readErr
}

func (a *inventoryAdmin) GetReleaseByRequest(_ context.Context, group, id string) (adminv1.Release, error) {
	a.lookups++
	if a.lookupErr != nil {
		return adminv1.Release{}, a.lookupErr
	}
	if a.release.RequestID != id || a.release.ReleaseGroup != group {
		return adminv1.Release{}, &adminv1.APIError{Status: 404, Code: adminv1.ErrorNotFound}
	}
	return a.release, nil
}

func (a *inventoryAdmin) CreateInventoryRelease(_ context.Context, in adminclient.InventoryReleaseRequest) (adminv1.Release, error) {
	a.posts++
	a.request = in
	if a.writeErr != nil {
		return adminv1.Release{}, a.writeErr
	}
	a.release = adminv1.Release{ID: "assigned", ReleaseGroup: in.ReleaseGroup, RequestID: in.RequestID, BaseRevision: in.BaseRevision, CandidateRevision: "committed", State: "Committed"}
	return adminv1.Release{}, errors.New("lost response")
}

func TestInventoryFencesAndRecovery(t *testing.T) {
	live := adminv1.ResourceSelection{Kind: KindEntry, Namespace: "ns", Name: "chat", Revision: "entry1"}
	removed := adminv1.ResourceSelection{Kind: KindPluginVersion, Namespace: "ns", Name: "unused@v1", Revision: "plugin1"}
	ref := ObjectRef{Kind: KindEntry, Namespace: "ns", Name: "chat", UID: "uid", Generation: 1}
	refs := []ObjectRef{ref}
	makeRec := func(a *inventoryAdmin) *Reconciler {
		r := NewReconciler(a, Config{ReleaseGroup: "group"})
		r.pendingBatch[acceptKey(ref)] = live
		return r
	}
	fence := func() error { return nil }
	fresh := func() *inventoryAdmin {
		return &inventoryAdmin{inventory: adminclient.ReleaseInventory{WriterGeneration: []byte("3"), BaseRevision: "previous", Objects: []adminv1.ResourceSelection{removed, live}}}
	}
	denied := &adminv1.APIError{Status: 403, Code: adminv1.ErrorForbidden}
	for _, tc := range []struct {
		name         string
		mutate       func(*inventoryAdmin)
		reads, posts int
	}{
		{"inventory denied", func(a *inventoryAdmin) { a.readErr = denied }, 0, 0},
		{"missing live", func(a *inventoryAdmin) { a.inventory.Objects = a.inventory.Objects[:1] }, 0, 0},
		{"stale revision", func(a *inventoryAdmin) { a.inventory.Objects[1].Revision = "new" }, 0, 0},
		{"duplicate", func(a *inventoryAdmin) { a.inventory.Objects = append(a.inventory.Objects, removed) }, 0, 0},
		{"foreign", func(a *inventoryAdmin) { a.inventory.Objects[0].Namespace = "other" }, 0, 0},
		{"unknown", func(a *inventoryAdmin) { a.inventory.Objects[0].Kind = "Other" }, 0, 0},
		{"base advanced", func(a *inventoryAdmin) { a.inventory.BaseRevision = "new" }, 0, 0},
		{"lookup denied", func(a *inventoryAdmin) { a.lookupErr = denied }, 1, 0},
		{"writer revoked before post", func(a *inventoryAdmin) { a.writeErr = denied }, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := fresh()
			tc.mutate(a)
			if _, err := makeRec(a).PublishReadyBatch(t.Context(), refs, "previous", fence); err == nil || a.inventoryReads != 1 || a.lookups != tc.reads || a.posts != tc.posts || a.release.ID != "" {
				t.Fatalf("unexpected result: %v, calls %d/%d/%d", err, a.inventoryReads, a.lookups, a.posts)
			}
		})
	}
	a := fresh()
	r := makeRec(a)
	if _, err := r.PublishReadyBatch(t.Context(), nil, "previous", fence); err == nil || a.inventoryReads != 0 {
		t.Fatal("empty snapshot reached Admin")
	}
	r.pendingBatch["other"] = removed
	if _, err := r.PublishReadyBatch(t.Context(), refs, "previous", fence); err == nil || a.inventoryReads != 0 {
		t.Fatal("partial snapshot reached Admin")
	}
	delete(r.pendingBatch, "other")
	calls := 0
	if _, err := r.PublishReadyBatch(t.Context(), refs, "previous", func() error {
		calls++
		if calls == 2 {
			return errors.New("watch changed")
		}
		return nil
	}); err == nil || a.posts != 0 {
		t.Fatal("stale snapshot submitted")
	}
	a = fresh()
	got, err := makeRec(a).PublishReadyBatch(t.Context(), refs, "previous", fence)
	if err != nil || got.ID != "assigned" || a.posts != 1 || a.lookups != 2 || len(a.request.Inventory.Removed) != 1 || a.request.Inventory.Removed[0] != removed {
		t.Fatalf("recovery: %+v %v", got, err)
	}
	a.inventory.BaseRevision = "committed"
	a.inventory.Objects = []adminv1.ResourceSelection{live, removed}
	for range 3 {
		again, err := makeRec(a).PublishReadyBatch(t.Context(), refs, "committed", fence)
		if err != nil || again.ID != got.ID || a.posts != 1 {
			t.Fatalf("restart duplicated release: %v", err)
		}
	}
	if a.inventoryReads != 4 || a.lookups != 5 {
		t.Fatal("expected one inventory read and one lookup per repair plus one recovery lookup")
	}
}
