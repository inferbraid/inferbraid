package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/control/discovery"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func TestDiscoveryWriterPrincipalAndDraftScope(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })
	s := New(st, nil)
	s.DiscoveryAuthority = discovery.NewAuthority(st, discovery.Options{})
	key := discovery.BindingKey{Namespace: "default", PoolUID: "pool-1", BindingID: "binding-1"}
	if err := s.DiscoveryAuthority.CreateBinding(ctx, key, discovery.Definition{Source: "service"}); err != nil {
		t.Fatal(err)
	}
	put := func(kind, name string, value any) {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Txn(ctx, func(tx store.Txn) error {
			return tx.Put(ctx, store.Object{
				Key: store.Key{Namespace: key.Namespace, Kind: kind, Name: name}, Revision: "1", Payload: data,
			}, "")
		}); err != nil {
			t.Fatal(err)
		}
	}
	put("BackendPool", "pool", adminv1.BackendPool{
		Meta: adminv1.ResourceMeta{UID: key.PoolUID},
		Spec: adminv1.BackendPoolSpec{Discovery: &adminv1.DiscoverySpec{BindingID: key.BindingID}},
	})
	put("Entry", "chat", adminv1.Entry{Spec: adminv1.EntrySpec{ReleaseGroup: "blue"}})
	put("ModelRoute", "chat-model", adminv1.ModelRoute{
		EntryID: "chat", Spec: adminv1.ModelRouteSpec{Targets: []adminv1.RouteTarget{{Pool: "pool"}}},
	})
	for _, tt := range []struct{ token, subject, group string }{
		{"owner", "controller-a", "blue"},
		{"owner-rotated-token", "controller-a", "blue"},
		{"other-subject", "controller-b", "blue"},
		{"other-group", "controller-a", "green"},
		{"no-subject", "", "blue"},
	} {
		s.Tokens[tt.token] = TokenGrant{
			Subject: tt.subject, Namespaces: map[string]bool{"default": true},
			ReleaseGroups: map[string]bool{tt.group: true},
			Permissions: map[string]bool{
				adminv1.PermissionDiscoveryRead: true, adminv1.PermissionDiscoveryWrite: true,
				adminv1.PermissionObservationClaim: true,
			},
		}
	}
	for token, permission := range map[string]string{
		"observe-only": adminv1.PermissionObservationClaim, "write-only": adminv1.PermissionDiscoveryWrite,
	} {
		s.Tokens[token] = TokenGrant{
			Subject: "controller-a", Namespaces: map[string]bool{"default": true},
			ReleaseGroups: map[string]bool{"blue": true}, Permissions: map[string]bool{permission: true},
		}
	}
	const bindings = "/admin/v1/namespaces/default/discovery/bindings"
	request := func(token, method, path string, body any, want int) *httptest.ResponseRecorder {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequestWithContext(ctx, method, bindings+path, bytes.NewReader(data))
		r.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		s.Handler().ServeHTTP(response, r)
		if response.Code != want {
			t.Errorf("%s %s as %s = %d, want %d: %s", method, path, token, response.Code, want, response.Body)
		}
		return response
	}
	handoff := adminv1.SetWriterRequest{PoolUID: key.PoolUID, ExpectedGeneration: "0", WriterID: "controller-replica"}
	request("other-group", http.MethodPut, "/binding-1/writer", handoff, http.StatusForbidden)
	request("no-subject", http.MethodPut, "/binding-1/writer", handoff, http.StatusForbidden)
	request("owner", http.MethodPut, "/binding-1/writer", handoff, http.StatusOK)
	handoff.ExpectedGeneration = "1"
	request("other-subject", http.MethodPut, "/binding-1/writer", handoff, http.StatusForbidden)
	request("owner-rotated-token", http.MethodPut, "/binding-1/writer", handoff, http.StatusOK)

	for _, token := range []string{"other-subject", "other-group"} {
		request(token, http.MethodPut, "/binding-1/endpoints", adminv1.ReplaceEndpointsRequest{
			PoolUID: key.PoolUID, WriterGeneration: "2", InventoryVersion: "1", Endpoints: []adminv1.Endpoint{},
		}, http.StatusForbidden)
		request(token, http.MethodPost, "/binding-1/observations", adminv1.ClaimObservationRequest{
			PoolUID: key.PoolUID, WriterGeneration: "2", RequestID: "claim",
		}, http.StatusForbidden)
		request(token, http.MethodPost, "/binding-1/observations/ack", discovery.AdminObservationResult{
			PoolUID: key.PoolUID, WriterGeneration: "2", InventoryVersion: "1", RoundID: "round-1",
		}, http.StatusForbidden)
	}
	snapshot, err := s.DiscoveryAuthority.Snapshot(ctx, key)
	if err != nil || snapshot.Writer.Generation != 2 || snapshot.Inventory.Version != 0 {
		t.Fatalf("denied requests changed binding: %+v, error: %v", snapshot, err)
	}
	response := request("other-group", http.MethodGet, "", nil, http.StatusOK)
	var listed struct {
		Bindings []adminv1.DiscoveryBinding `json:"bindings"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &listed); err != nil || len(listed.Bindings) != 0 {
		t.Fatalf("out-of-scope list = %s (%v)", response.Body, err)
	}

	inventory := adminv1.ReplaceEndpointsRequest{
		PoolUID: key.PoolUID, WriterGeneration: "2", InventoryVersion: "1", Endpoints: []adminv1.Endpoint{},
	}
	request("owner", http.MethodPut, "/binding-1/endpoints", inventory, http.StatusOK)
	if err := s.DiscoveryAuthority.RegisterRefresh(ctx, key, discovery.RefreshRegistration{
		RefreshID: "refresh", InstanceID: "dp", SessionGeneration: "one",
	}); err != nil {
		t.Fatal(err)
	}
	response = request("observe-only", http.MethodPost, "/binding-1/observations", adminv1.ClaimObservationRequest{
		PoolUID: key.PoolUID, WriterGeneration: "2", RequestID: "claim",
	}, http.StatusOK)
	var claim adminv1.ObservationClaim
	if err := json.Unmarshal(response.Body.Bytes(), &claim); err != nil || claim.RoundID == "" {
		t.Fatalf("observation claim = %s (%v)", response.Body, err)
	}
	snapshot, err = s.DiscoveryAuthority.Snapshot(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	ack := discovery.AdminObservationResult{
		PoolUID: key.PoolUID, WriterGeneration: "2", InventoryVersion: "2", RoundID: claim.RoundID,
		InventoryDigest: snapshot.Inventory.Digest, FullInventory: true, Endpoints: []adminv1.Endpoint{},
	}
	request("observe-only", http.MethodPost, "/binding-1/observations/ack", ack, http.StatusForbidden)
	inventory.ObservationRoundID, inventory.InventoryVersion = claim.RoundID, "2"
	request("write-only", http.MethodPut, "/binding-1/endpoints", inventory, http.StatusForbidden)
	request("other-subject", http.MethodPut, "/binding-1/endpoints", inventory, http.StatusForbidden)
	ack.FullInventory, ack.InventoryVersion, ack.Endpoints = false, "1", nil
	request("observe-only", http.MethodPost, "/binding-1/observations/ack", ack, http.StatusOK)
	if err := s.DiscoveryAuthority.RegisterRefresh(ctx, key, discovery.RefreshRegistration{
		RefreshID: "next-refresh", InstanceID: "dp", SessionGeneration: "one",
	}); err != nil {
		t.Fatal(err)
	}
	response = request("owner", http.MethodPost, "/binding-1/observations", adminv1.ClaimObservationRequest{
		PoolUID: key.PoolUID, WriterGeneration: "2", RequestID: "next-claim",
	}, http.StatusOK)
	if err := json.Unmarshal(response.Body.Bytes(), &claim); err != nil || claim.RoundID == ack.RoundID {
		t.Fatalf("observation claim = %s (%v)", response.Body, err)
	}
	inventory.ObservationRoundID = claim.RoundID
	request("owner", http.MethodPut, "/binding-1/endpoints", inventory, http.StatusOK)

	// A stored active plan from before partition-scoping metadata was
	// introduced still constrains access, even if the draft shows an
	// otherwise authorized group.
	candidate := planv1.Plan{SchemaVersion: planv1.SchemaVersion, ReleaseGroup: "green", Pools: []planv1.BackendPool{{
		Namespace: key.Namespace, UID: key.PoolUID, DiscoveryBindingID: key.BindingID,
	}}}
	plan, err := json.Marshal(candidate)
	if err != nil {
		t.Fatal(err)
	}
	coordinator := release.NewCoordinator("green", st, nil)
	if _, err := coordinator.BeginRelease(ctx, release.ReleaseRequest{
		ReleaseID: "fixture-release", CandidateRevision: "one", PlanDigest: "fixture-digest",
		Plan: plan, WarmDeadline: time.Now().Add(time.Minute),
		FenceBindings: func(ctx context.Context, tx store.Txn) error {
			return discovery.FenceReleaseBindings(ctx, tx, candidate)
		},
	}); err != nil {
		t.Fatal(err)
	}
	inventory.ObservationRoundID, inventory.InventoryVersion = "", "3"
	request("owner", http.MethodPut, "/binding-1/endpoints", inventory, http.StatusForbidden)
	request("other-group", http.MethodPut, "/binding-1/endpoints", inventory, http.StatusForbidden)
	handoff.ExpectedGeneration = "2"
	request("owner", http.MethodPut, "/binding-1/writer", handoff, http.StatusForbidden)
	grant := s.Tokens["owner-rotated-token"]
	grant.ReleaseGroups["green"] = true
	request("owner-rotated-token", http.MethodPut, "/binding-1/endpoints", inventory, http.StatusOK)
	request("owner-rotated-token", http.MethodPut, "/binding-1/writer", handoff, http.StatusOK)
}

func TestDiscoveryLegacyWriterRequiresControlledReacquisition(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })
	s := New(st, nil)
	s.DiscoveryAuthority = discovery.NewAuthority(st, discovery.Options{})
	key := discovery.BindingKey{Namespace: "default", PoolUID: "fixture-pool", BindingID: "fixture-binding"}
	if err := s.DiscoveryAuthority.CreateBinding(ctx, key, discovery.Definition{Source: "service"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DiscoveryAuthority.HandoffWriter(ctx, key, discovery.HandoffWriterRequest{
		WriterID: "inferbraid-operator",
	}); err != nil {
		t.Fatal(err)
	}
	// Only a separately trusted migration principal can adopt a legacy writer.
	migration := OperatorTokenGrant()
	migration.AllowCRDSource = false
	s.Tokens["operator"] = migration
	scoped := OperatorTokenGrant()
	scoped.Namespaces = map[string]bool{"default": true}
	s.Tokens["scoped"] = scoped

	const base = "/admin/v1/namespaces/default/discovery/bindings/fixture-binding/"
	for _, tt := range []struct {
		token, path, body string
		status            int
	}{
		{"operator", "endpoints", `{"poolUid":"fixture-pool","writerGeneration":"1","inventoryVersion":"1","endpoints":[]}`, http.StatusPreconditionFailed},
		{"scoped", "writer", `{"poolUid":"fixture-pool","expectedGeneration":"1","writerId":"inferbraid-operator"}`, http.StatusForbidden},
		{"operator", "writer", `{"poolUid":"fixture-pool","expectedGeneration":"1","writerId":"inferbraid-operator"}`, http.StatusOK},
		{"operator", "endpoints", `{"poolUid":"fixture-pool","writerGeneration":"2","inventoryVersion":"1","endpoints":[]}`, http.StatusOK},
	} {
		r := httptest.NewRequestWithContext(ctx, http.MethodPut, base+tt.path, bytes.NewBufferString(tt.body))
		r.Header.Set("Authorization", "Bearer "+tt.token)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, r)
		if rec.Code != tt.status {
			t.Errorf("%s as %s = %d, want %d: %s", tt.path, tt.token, rec.Code, tt.status, rec.Body)
		}
	}
}
