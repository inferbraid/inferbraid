package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/discovery"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/store/postgres"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func ownerFixture(t *testing.T) store.Store {
	t.Helper()
	st, err := sqlite.Open(t.TempDir() + "/ownership.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	return st
}

func TestOwnershipHandoff(t *testing.T) { testOwnershipHandoff(t, ownerFixture(t)) }

func TestOwnershipIsolatedPostgres(t *testing.T) {
	dsn := os.Getenv("INFERBRAID_OWNERSHIP_EMPTY_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("requires a disposable empty PostgreSQL database")
	}
	st, err := postgres.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close(t.Context()) }()
	rows, err := st.List(t.Context(), store.ListFilter{})
	if err != nil || len(rows) != 0 {
		t.Fatal("expected an empty disposable store")
	}
	testOwnershipHandoff(t, st)
}

func testOwnershipHandoff(t *testing.T, st store.Store) {
	ctx := t.Context()
	s := New(st, nil)
	s.DiscoveryAuthority = discovery.NewAuthority(st, discovery.Options{})
	if err := s.BindOperator(ctx, "old", "default", "default", OperatorTokenGrant()); err != nil {
		t.Fatal(err)
	}
	const path = "/admin/v1/namespaces/default/pools/model"
	put := func(token, uid, gen, rev string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, http.MethodPut, path, strings.NewReader(`{"kind":"self_hosted","discovery":{"source":"selector","bindingId":"binding"}}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set(adminv1.HeaderSourceKind, "crd")
		req.Header.Set(adminv1.HeaderSourceExternalID, uid)
		req.Header.Set(adminv1.HeaderSourceGeneration, gen)
		if rev != "" {
			req.Header.Set("If-Match", rev)
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec
	}
	res := put("old", "model-uid", "1", "")
	var pool adminv1.BackendPool
	if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &pool) != nil {
		t.Fatal(res.Code, res.Body.String())
	}
	key := store.Key{Namespace: "default", Kind: "BackendPool", Name: "model"}
	before, err := st.Snapshot(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	binding := discovery.BindingKey{Namespace: key.Namespace, PoolUID: pool.Meta.UID, BindingID: "binding"}
	snapshot, err := s.DiscoveryAuthority.Snapshot(ctx, binding)
	if err != nil {
		t.Fatal(err)
	}
	// Capture an already authorized request before the handoff.
	capture := func(action string) context.Context {
		r := httptest.NewRequestWithContext(ctx, "PUT", path, nil)
		r.Header.Set("Authorization", "Bearer old")
		if _, ok := s.authorize(httptest.NewRecorder(), r, action, "default", "default"); !ok {
			t.Fatal("authorization failed")
		}
		return r.Context()
	}
	old := capture(adminv1.PermissionPoolWrite)
	pub := capture(adminv1.PermissionReleaseCreate)
	batch := adminv1.ReleaseRequest{RequestID: "request", ReleaseGroup: "default", Selections: []adminv1.ResourceSelection{{Namespace: "default", Kind: "pool", Name: key.Name, Revision: before.Revision}}}
	check := func() error { return st.Txn(pub, func(tx store.Txn) error { return GuardPublication(pub, tx, batch) }) }
	if err := check(); err != nil {
		t.Fatal(err)
	}
	receipt := releaseIdempotency{RequestID: batch.RequestID, ReleaseGroup: "default", WriterGeneration: 1, Fingerprint: releaseRequestFingerprint(batch)}
	if _, err := s.writeReleaseIdempotency(pub, batch, receipt); err != nil {
		t.Fatal(err)
	}
	if record, err := s.readReleaseIdempotency(pub, batch); err != nil || record == nil {
		t.Fatal("original writer cannot recover", err)
	}
	initial := s.Tokens["old"]
	delete(s.Tokens, "old")
	if _, err := s.readReleaseIdempotency(pub, batch); !errors.Is(err, errScope) {
		t.Fatal("removed writer read receipt", err)
	}
	s.Tokens["old"] = initial
	oldWriter := requestGrant(capture(adminv1.PermissionDiscoveryWrite))
	oldClaim := requestGrant(capture(adminv1.PermissionObservationClaim))
	actor := TokenGrant{Subject: "maintainer", Permissions: map[string]bool{PermissionTransfer: true}}
	transfer := TransferRequest{Group: "default", Namespace: "default", ExpectedGeneration: 1, NextWriter: "replacement", BaseRevision: "stale"}
	if err := s.TransferOperator(ctx, s.Tokens["test-token"], transfer); !errors.Is(err, errScope) {
		t.Fatal(err)
	}
	if err := check(); err != nil {
		t.Fatal("unauthorized transfer froze group", err)
	}
	testForeignEntry(pub, t, s, batch, actor)
	if err := s.TransferOperator(ctx, actor, transfer); !errors.Is(err, errScope) {
		t.Fatal(err)
	}
	if err := check(); !errors.Is(err, errScope) {
		t.Fatal("failed transfer did not freeze publication", err)
	}
	if res := put("old", "model-uid", "2", before.Revision); res.Code != 403 {
		t.Fatal(res.Code)
	}
	transfer.BaseRevision = ""
	if err := s.TransferOperator(ctx, actor, transfer); err != nil {
		t.Fatal(err)
	}
	if err := s.TransferOperator(ctx, actor, transfer); !errors.Is(err, errScope) {
		t.Fatal(err)
	}
	if err := s.BindOperator(ctx, "restart", "default", "default", OperatorTokenGrant()); !errors.Is(err, errScope) {
		t.Fatal("old startup acquired ownership", err)
	}
	next := OperatorTokenGrant()
	next.Subject = "replacement"
	next.WriterGeneration = 2
	if err := s.BindOperator(ctx, "next", "default", "default", next); err != nil {
		t.Fatal(err)
	}
	if _, err := s.readReleaseIdempotency(pub, batch); !errors.Is(err, errScope) {
		t.Fatal("old release replay", err)
	}
	if err := st.Txn(old, func(tx store.Txn) error {
		return GuardDeclaration(old, tx, key, before, adminv1.Source{Kind: "crd", ExternalID: "model-uid", Generation: "2"}, "late", nil)
	}); !errors.Is(err, errScope) {
		t.Fatal("late write", err)
	}
	for _, g := range []TokenGrant{oldWriter, oldClaim} {
		if err := st.Txn(ctx, func(tx store.Txn) error { return g.guardBinding(ctx, tx, binding) }); !errors.Is(err, discovery.ErrWriterForbidden) {
			t.Fatal("late inventory or claim", err)
		}
	}
	after, err := s.DiscoveryAuthority.Snapshot(ctx, binding)
	if err != nil || !reflect.DeepEqual(snapshot, after) {
		t.Fatal("discovery state changed", err)
	}
	audit, err := st.Snapshot(ctx, store.Key{Namespace: "_system", Kind: "ownership_transfer", Name: "default/2"})
	var event transferAudit
	if err != nil || json.Unmarshal(audit.Payload, &event) != nil || event.Actor != actor.Subject || event.Previous != initial.Subject || event.Next != next.Subject || event.Generation != 2 || event.Group != "default" || event.Namespace != "default" || event.At.IsZero() {
		t.Fatal("incorrect handoff audit", err, event)
	}
	c := release.NewCoordinator("default", st, nil)
	if _, err := c.BeginRelease(ctx, release.ReleaseRequest{ReleaseID: "bypass", CandidateRevision: "r", PlanDigest: "digest", WarmDeadline: time.Now().Add(time.Minute)}); !errors.Is(err, store.ErrConflict) || len(c.Snapshot().Releases) != 0 {
		t.Fatal("unfenced candidate accepted", err)
	}
	if r := put("next", "new-uid", "2", before.Revision); r.Code != 403 {
		t.Fatal("same-name replacement", r.Code)
	}
	actual, err := st.Snapshot(ctx, key)
	if err != nil || !reflect.DeepEqual(actual, before) {
		t.Fatal("rejected writes changed the draft", err)
	}
	results := make(chan int, 3)
	start := make(chan struct{})
	for _, token := range []string{"old", "next", "next"} {
		go func() { <-start; results <- put(token, "model-uid", "2", before.Revision).Code }()
	}
	close(start)
	counts := map[int]int{}
	for range 3 {
		counts[<-results]++
	}
	if counts[403] != 1 || counts[200] != 1 || counts[412] != 1 {
		t.Fatalf("CAS race: %v", counts)
	}
}

func TestLegacyCRDRequiresExplicitMigration(t *testing.T) {
	st := ownerFixture(t)
	ctx := t.Context()
	key := store.Key{Namespace: "default", Kind: "Entry", Name: "legacy"}
	legacy := store.Object{Key: key, Revision: "r1", Payload: []byte(`{"meta":{"source":{"kind":"crd","externalId":"uid"}}}`)}
	if err := st.Txn(ctx, func(tx store.Txn) error { return tx.Put(ctx, legacy, "") }); err != nil {
		t.Fatal(err)
	}
	s := New(st, nil)
	if err := s.BindOperator(ctx, "old", "default", "default", OperatorTokenGrant()); !errors.Is(err, errScope) {
		t.Fatal(err)
	}
	for _, method := range []string{"PUT", "DELETE"} {
		req := httptest.NewRequestWithContext(ctx, method, "/admin/v1/namespaces/default/entries/legacy", strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer test-token")
		req.Header.Set("If-Match", "r1")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != 403 {
			t.Fatal(rec.Code, rec.Body.String())
		}
	}
	if err := st.Txn(ctx, func(tx store.Txn) error {
		return GuardPublication(ctx, tx, adminv1.ReleaseRequest{ReleaseGroup: "default"})
	}); !errors.Is(err, errScope) {
		t.Fatal(err)
	}
	after, err := st.Snapshot(ctx, key)
	if err != nil || !reflect.DeepEqual(legacy, after) {
		t.Fatal("legacy state changed", err)
	}
}

// Simulate a conflicting entry persisted by an older CP. Even the original
// idempotency key must not recover a result while exclusivity is unproven.
func testForeignEntry(pub context.Context, t *testing.T, s *Server, batch adminv1.ReleaseRequest, actor TokenGrant) {
	t.Helper()
	ctx := t.Context()
	key := store.Key{Namespace: "other", Kind: "Entry", Name: "chat"}
	obj := store.Object{Key: key, Revision: "legacy", Payload: []byte(`{"meta":{"name":"chat","namespace":"other","revision":"legacy"},"spec":{}}`)}
	if err := s.Store.Txn(ctx, func(tx store.Txn) error { return tx.Put(ctx, obj, "") }); err != nil {
		t.Fatal(err)
	}
	other := New(s.Store, nil)
	other.Coordinator = release.NewCoordinator("other", s.Store, nil)
	for _, method := range []string{"PUT", "DELETE"} {
		r := httptest.NewRequestWithContext(ctx, method, "/admin/v1/namespaces/other/entries/chat", strings.NewReader(`{"releaseGroup":"other"}`))
		r.Header.Set("Authorization", "Bearer test-token")
		r.Header.Set("If-Match", "legacy")
		w := httptest.NewRecorder()
		other.Handler().ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatalf("foreign prior group %s: %d", method, w.Code)
		}
	}
	if got, err := s.readReleaseIdempotency(pub, batch); !errors.Is(err, errScope) || got != nil {
		t.Fatal("replayed across group conflict", got, err)
	}
	if err := s.BindOperator(ctx, "reopen", "default", "default", OperatorTokenGrant()); !errors.Is(err, errScope) {
		t.Fatal("reopened conflicted group", err)
	}
	req := TransferRequest{Group: "default", Namespace: "default", ExpectedGeneration: 1, NextWriter: "replacement"}
	for range 2 {
		if err := s.TransferOperator(ctx, actor, req); !errors.Is(err, errScope) {
			t.Fatal("transferred conflicted group", err)
		}
	}
	raw, err := s.Store.Snapshot(ctx, registryKey)
	var state registryState
	if err != nil || json.Unmarshal(raw.Payload, &state) != nil {
		t.Fatal("invalid registry", err)
	}
	o := state.Groups["default"]
	if o == nil || !o.Frozen || o.Generation != 1 || o.Writer != "operator" {
		t.Fatal("lost writer fence")
	}
	audit, err := s.Store.(store.Lister).List(ctx, store.ListFilter{Kind: "ownership_transfer"})
	if err != nil || len(audit) != 0 {
		t.Fatal("failed transfer emitted success audit", err)
	}
	got, err := s.Store.Snapshot(ctx, key)
	if err != nil || !reflect.DeepEqual(got, obj) {
		t.Fatal("conflict changed foreign entry", err)
	}
	// Remove only the test-injected legacy row, then retry the handoff.
	if err := s.Store.Txn(ctx, func(tx store.Txn) error { return tx.Delete(ctx, key, obj.Revision) }); err != nil {
		t.Fatal(err)
	}
}
