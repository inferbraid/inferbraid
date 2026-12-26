package admin

import (
	"errors"
	"net/http/httptest"
	"reflect"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func TestCandidateScopeRechecksImplicitReferencesAndLiveGrant(t *testing.T) {
	st := ownerFixture(t)
	s := New(st, nil)
	ctx := t.Context()
	key := store.Key{Namespace: "a", Kind: "Entry", Name: "chat"}
	if err := st.Txn(ctx, func(tx store.Txn) error {
		return tx.Put(ctx, store.Object{Key: key, Revision: "1", Payload: []byte(`{"meta":{"revision":"1"}}`)}, "")
	}); err != nil {
		t.Fatal(err)
	}
	g := s.Tokens["test-token"]
	g.Namespaces = map[string]bool{"a": true}
	s.Tokens["test-token"] = g
	r := httptest.NewRequestWithContext(ctx, "POST", "/admin/v1/releases", nil)
	r.Header.Set("Authorization", "Bearer test-token")
	if _, ok := s.authorize(httptest.NewRecorder(), r, adminv1.PermissionReleaseCreate, "", "default"); !ok {
		t.Fatal("authorization failed")
	}
	req := adminv1.ReleaseRequest{RequestID: "test", ReleaseGroup: "default", Selections: []adminv1.ResourceSelection{{Namespace: "a", Kind: "Entry", Name: "chat", Revision: "1"}}}
	p := planv1.Plan{ReleaseGroup: "default", SelectedDeclarations: []planv1.ResourceVersion{planv1.ResourceVersion(req.Selections[0])}}
	if err := st.Txn(r.Context(), func(tx store.Txn) error {
		var err error
		req.PreviewRef, err = intentRef(r.Context(), tx, requestGrant(r.Context()), req, p)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check := func(candidate planv1.Plan, want error) {
		t.Helper()
		err := st.Txn(r.Context(), func(tx store.Txn) error { return GuardCandidate(r.Context(), tx, req, candidate) })
		if !errors.Is(err, want) {
			t.Fatalf("guard = %v, want %v", err, want)
		}
	}
	check(p, nil)
	before, err := st.(store.Lister).List(ctx, store.ListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, inject := range []func(*planv1.Plan){
		func(p *planv1.Plan) {
			p.AuthorizedRoutes = []planv1.AuthorizedRoute{{Namespace: "a", PoolTargets: []planv1.PoolTarget{{Namespace: "b"}}}}
		},
		func(p *planv1.Plan) { p.Stages = []planv1.Stage{{Namespace: "b"}} },
		func(p *planv1.Plan) { p.PluginVersions = []planv1.PinnedPluginVersion{{Namespace: "b"}} },
		func(p *planv1.Plan) { p.CredentialVersions = []planv1.PinnedCredentialVersion{{Namespace: "b"}} },
		func(p *planv1.Plan) { p.ReleaseGroup = "other" },
		func(p *planv1.Plan) { p.SelectedDeclarations = nil },
		func(p *planv1.Plan) { p.SelectedDeclarations[0].Revision = "forged" },
	} {
		candidate := p.Clone()
		inject(&candidate)
		check(candidate, errScope)
	}
	delete(g.Permissions, adminv1.PermissionEntryRead)
	check(p, errScope)
	after, err := st.(store.Lister).List(ctx, store.ListFilter{})
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("denied transaction mutated state", err)
	}
}
