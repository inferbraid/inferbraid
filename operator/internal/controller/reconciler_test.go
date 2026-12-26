package controller_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/operator/adminclient"
	operatorv1alpha1 "github.com/inferbraid/inferbraid/operator/api/v1alpha1"
	"github.com/inferbraid/inferbraid/operator/internal/controller"
	"github.com/inferbraid/inferbraid/operator/internal/discovery"
	"github.com/inferbraid/inferbraid/operator/internal/status"
)

type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time { return c.t }

type fakeAdmin struct {
	mu sync.Mutex

	entries      map[string]adminv1.Entry
	pools        map[string]adminv1.BackendPool
	credentials  map[string]adminv1.Credential
	releases     map[string]adminv1.Release
	createCalls  int
	deletePools  int
	lastRelease  adminv1.ReleaseRequest
	inventories  map[string]adminv1.EndpointInventory
	writerGens   map[string]string
	failCreate   error
	createOnceOK bool
}

func newFakeAdmin() *fakeAdmin {
	return &fakeAdmin{
		entries:     map[string]adminv1.Entry{},
		pools:       map[string]adminv1.BackendPool{},
		credentials: map[string]adminv1.Credential{},
		releases:    map[string]adminv1.Release{},
		inventories: map[string]adminv1.EndpointInventory{},
		writerGens:  map[string]string{},
	}
}

func (f *fakeAdmin) key(ns, name string) string { return ns + "/" + name }

func (f *fakeAdmin) PutEntryWithAuthMode(_ context.Context, namespace, name, _ string, spec adminv1.EntrySpec, authMode string) (adminv1.Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	entry := adminv1.Entry{
		Meta: adminv1.ResourceMeta{
			Namespace: namespace, Name: name, UID: "admin-" + name, Revision: "rev-entry-1",
			Source: adminv1.Source{Kind: "crd", ExternalID: "entry-uid", Generation: "3"},
		},
		Spec:     spec,
		AuthMode: authMode,
	}
	f.entries[f.key(namespace, name)] = entry
	return entry, nil
}

func (f *fakeAdmin) GetEntry(_ context.Context, namespace, name string) (adminv1.Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	entry, ok := f.entries[f.key(namespace, name)]
	if !ok {
		return adminv1.Entry{}, &adminv1.APIError{Code: adminv1.ErrorNotFound, Status: 404}
	}
	return entry, nil
}

func (f *fakeAdmin) DeleteEntry(context.Context, string, string, string) error { return nil }

func (f *fakeAdmin) PutRoute(context.Context, string, string, string, string, adminv1.ModelRouteSpec) (adminv1.ModelRoute, error) {
	return adminv1.ModelRoute{}, nil
}
func (f *fakeAdmin) GetRoute(context.Context, string, string, string) (adminv1.ModelRoute, error) {
	return adminv1.ModelRoute{}, &adminv1.APIError{Code: adminv1.ErrorNotFound, Status: 404}
}
func (f *fakeAdmin) DeleteRoute(context.Context, string, string, string, string) error { return nil }

func (f *fakeAdmin) PutPool(_ context.Context, namespace, name, _ string, spec adminv1.BackendPoolSpec) (adminv1.BackendPool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	pool := adminv1.BackendPool{
		Meta: adminv1.ResourceMeta{Namespace: namespace, Name: name, UID: "admin-" + name, Revision: "rev-pool-1", Source: adminv1.Source{Kind: "crd", ExternalID: "pool-uid", Generation: "1"}},
		Spec: spec,
	}
	if _, exists := f.pools[f.key(namespace, name)]; exists {
		pool.Meta.Source.Generation = "2"
	}
	f.pools[f.key(namespace, name)] = pool
	return pool, nil
}

func (f *fakeAdmin) GetPool(_ context.Context, namespace, name string) (adminv1.BackendPool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	pool, ok := f.pools[f.key(namespace, name)]
	if !ok {
		return adminv1.BackendPool{}, &adminv1.APIError{Code: adminv1.ErrorNotFound, Status: 404}
	}
	return pool, nil
}

func (f *fakeAdmin) DeletePool(_ context.Context, namespace, name, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deletePools++
	delete(f.pools, f.key(namespace, name))
	return nil
}

func (f *fakeAdmin) PutPluginVersion(context.Context, string, string, string, string, adminv1.PluginVersionSpec) (adminv1.PluginVersion, error) {
	return adminv1.PluginVersion{}, nil
}
func (f *fakeAdmin) GetPluginVersion(context.Context, string, string, string) (adminv1.PluginVersion, error) {
	return adminv1.PluginVersion{}, &adminv1.APIError{Code: adminv1.ErrorNotFound, Status: 404}
}
func (f *fakeAdmin) DeletePluginVersion(context.Context, string, string, string, string) error {
	return nil
}

func (f *fakeAdmin) PutCredential(_ context.Context, namespace, name, _ string, _ adminv1.CredentialWrite) (adminv1.Credential, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cred := adminv1.Credential{
		Meta: adminv1.ResourceMeta{Namespace: namespace, Name: name, UID: "admin-" + name, Revision: "rev-cred-1", Source: adminv1.Source{Kind: "crd", ExternalID: "cred-uid", Generation: "1"}},
	}
	f.credentials[f.key(namespace, name)] = cred
	return cred, nil
}

func (f *fakeAdmin) GetCredential(_ context.Context, namespace, name string) (adminv1.Credential, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cred, ok := f.credentials[f.key(namespace, name)]
	if !ok {
		return adminv1.Credential{}, &adminv1.APIError{Code: adminv1.ErrorNotFound, Status: 404}
	}
	return cred, nil
}

func (f *fakeAdmin) DeleteCredential(context.Context, string, string, string) error { return nil }

func (f *fakeAdmin) GetReleaseInventory(context.Context, string) (adminclient.ReleaseInventory, error) {
	return adminclient.ReleaseInventory{WriterGeneration: []byte("1"), Objects: []adminv1.ResourceSelection{{Namespace: "ns", Kind: "Entry", Name: "chat", Revision: "rev-entry-1"}}}, nil
}
func (f *fakeAdmin) GetReleaseByRequest(ctx context.Context, group, id string) (adminv1.Release, error) {
	return f.GetRelease(ctx, "rel-"+id)
}
func (f *fakeAdmin) CreateInventoryRelease(_ context.Context, req adminclient.InventoryReleaseRequest) (adminv1.Release, error) {
	in := req.ReleaseRequest
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createCalls++
	f.lastRelease = in
	if f.failCreate != nil && !f.createOnceOK {
		return adminv1.Release{}, f.failCreate
	}
	release := adminv1.Release{
		ID: "rel-" + in.RequestID, RequestID: in.RequestID, ReleaseGroup: in.ReleaseGroup,
		BaseRevision: in.BaseRevision, CandidateRevision: "cand-1", State: "Committed",
		Members: []adminv1.ReleaseMemberStatus{
			{InstanceID: "dp-1", AppliedRevision: ""},
			{InstanceID: "dp-2", AppliedRevision: ""},
		},
	}
	f.releases[release.ID] = release
	return release, nil
}

func (f *fakeAdmin) GetRelease(_ context.Context, id string) (adminv1.Release, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	release, ok := f.releases[id]
	if !ok {
		return adminv1.Release{}, &adminv1.APIError{Code: adminv1.ErrorNotFound, Status: 404}
	}
	return release, nil
}

func (f *fakeAdmin) GetStatus(context.Context) (adminv1.Status, error) {
	return adminv1.Status{}, nil
}

func (f *fakeAdmin) ListDiscoveryBindings(context.Context, string, string, string) ([]adminv1.DiscoveryBinding, error) {
	return nil, nil
}

func (f *fakeAdmin) SetDiscoveryWriter(_ context.Context, namespace, bindingID string, in adminv1.SetWriterRequest) (adminv1.DiscoveryBinding, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	gen := f.writerGens[bindingID]
	if gen == "" {
		gen = "1"
	}
	f.writerGens[bindingID] = gen
	return adminv1.DiscoveryBinding{
		Namespace: namespace, PoolUID: in.PoolUID, BindingID: bindingID, WriterGeneration: gen,
	}, nil
}

func (f *fakeAdmin) ReplaceEndpoints(_ context.Context, _, bindingID string, in adminv1.ReplaceEndpointsRequest) (adminv1.EndpointInventory, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	inv := adminv1.EndpointInventory{
		BindingID: bindingID, WriterGeneration: in.WriterGeneration,
		InventoryVersion: in.InventoryVersion, Endpoints: in.Endpoints,
	}
	f.inventories[bindingID] = inv
	return inv, nil
}

func (f *fakeAdmin) ClaimObservation(context.Context, string, string, adminv1.ClaimObservationRequest) (adminv1.ObservationClaim, error) {
	return adminv1.ObservationClaim{}, nil
}

type statusRecorder struct {
	mu     sync.Mutex
	writes []operatorv1alpha1.DeclarationStatus
}

func (s *statusRecorder) UpdateStatus(_ context.Context, _ string, object any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch value := object.(type) {
	case *operatorv1alpha1.Entry:
		s.writes = append(s.writes, value.Status)
	case *operatorv1alpha1.BackendPool:
		s.writes = append(s.writes, value.Status)
	case *operatorv1alpha1.Credential:
		s.writes = append(s.writes, value.Status)
	}
	return nil
}

type secretReader struct{}

func (secretReader) Authorized(string) bool { return true }
func (secretReader) Read(context.Context, string, string, string) ([]byte, error) {
	return []byte("token-material"), nil
}

func TestReconcileEntryAcceptedAndBatchPublishPartialNotProgrammed(t *testing.T) {
	admin := newFakeAdmin()
	statuses := &statusRecorder{}
	rec := controller.NewReconciler(admin, controller.Config{WriterID: "op-1", ReleaseGroup: "default"})
	rec.Status = statuses
	rec.Clock = fixedClock{t: time.Date(2026, 3, 20, 0, 0, 0, 0, time.UTC)}

	entry := &operatorv1alpha1.Entry{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "chat", UID: types.UID("entry-uid"), Generation: 3},
		Spec: operatorv1alpha1.EntrySpec{AuthMode: "trusted", EntrySpec: adminv1.EntrySpec{
			Listener: "public", Host: "api.example.com", PathPrefix: "/v1", MatchMode: "by_model", Protocol: adminv1.PluginMount{Active: "openai@v1"},
		}},
	}
	eval, err := rec.ReconcileDeclaration(context.Background(), controller.DeclarationSnapshot{
		Ref:   controller.ObjectRef{Namespace: "ns", Kind: controller.KindEntry, Name: "chat", UID: "entry-uid", Generation: 3},
		Entry: entry,
	})
	if err != nil {
		t.Fatalf("ReconcileDeclaration: %v", err)
	}

	if !conditionTrue(eval, status.ConditionAccepted) {
		t.Fatalf("expected Accepted: %#v", eval)
	}
	if eval.Programmed {
		t.Fatal("Accepted alone must not look Programmed")
	}

	release, err := rec.PublishReadyBatch(context.Background(), []controller.ObjectRef{{
		Namespace: "ns", Kind: controller.KindEntry, Name: "chat", UID: "entry-uid", Generation: 3,
	}}, "", func() error { return nil })
	if err != nil {
		t.Fatalf("PublishReadyBatch: %v", err)
	}
	if release.ID == "" || admin.createCalls != 1 {
		t.Fatalf("release=%#v createCalls=%d", release, admin.createCalls)
	}
	eval = status.Evaluate(controller.ReleaseFacts(3, true, "rev-entry-1", release))
	if eval.Programmed || !conditionReason(eval, status.ConditionProgrammed, status.ReasonReleasePending) {
		t.Fatalf("member apply without admission evidence must not be Programmed: %#v", eval)
	}

	// Lost response recovery uses the original release id.
	admin.failCreate = errors.New("lost response")
	again, err := rec.PublishReadyBatch(context.Background(), []controller.ObjectRef{{
		Namespace: "ns", Kind: controller.KindEntry, Name: "chat", UID: "entry-uid", Generation: 3,
	}}, "", func() error { return nil })
	if err != nil {
		t.Fatalf("PublishReadyBatch retry: %v", err)
	}
	if again.ID != release.ID || admin.createCalls != 1 {
		t.Fatalf("retry must reuse release id; got %#v createCalls=%d", again, admin.createCalls)
	}
}

func TestEmptyListRetainsAdminDraft(t *testing.T) {
	admin := newFakeAdmin()
	rec := controller.NewReconciler(admin, controller.Config{})
	admin.pools["ns/pool"] = adminv1.BackendPool{
		Meta: adminv1.ResourceMeta{
			Namespace: "ns", Name: "pool", Revision: "r1",
			Source: adminv1.Source{Kind: "crd", ExternalID: "new-uid", Generation: "2"},
		},
	}
	rec.KeepLiveDeclarations(nil)
	if admin.deletePools != 0 {
		t.Fatal("old UID must not delete recreated Admin mirror")
	}
	if _, err := admin.GetPool(context.Background(), "ns", "pool"); err != nil {
		t.Fatalf("mirror should remain: %v", err)
	}
}

func TestStaticPoolDiscoveryAndSecretDedupe(t *testing.T) {
	admin := newFakeAdmin()
	rec := controller.NewReconciler(admin, controller.Config{WriterID: "op-1"})
	rec.Secrets = secretReader{}
	rec.Status = &statusRecorder{}
	rec.Clock = fixedClock{t: time.Unix(10, 0).UTC()}

	pool := &operatorv1alpha1.BackendPool{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "ns", Name: "pool", UID: types.UID("pool-uid"), Generation: 1,
			Annotations: map[string]string{},
		},
		Spec: adminv1.BackendPoolSpec{
			Kind:     "self_hosted",
			Protocol: adminv1.PluginMount{Active: "openai@v1"},
			StaticEndpoints: []adminv1.Endpoint{{
				ID: "ep-1", Generation: "g1", Address: "10.0.0.1:8080", Selectable: true,
			}},
			Discovery: &adminv1.DiscoverySpec{BindingID: "bind-1", DefinitionRevision: "def-1"},
		},
	}
	if _, err := rec.ReconcileDeclaration(context.Background(), controller.DeclarationSnapshot{
		Ref:         controller.ObjectRef{Namespace: "ns", Kind: controller.KindBackendPool, Name: "pool", UID: "pool-uid", Generation: 1},
		BackendPool: pool,
	}); err != nil {
		t.Fatalf("pool reconcile: %v", err)
	}
	if _, ok := admin.inventories["bind-1"]; !ok {
		t.Fatal("expected static inventory publish")
	}

	cred := &operatorv1alpha1.Credential{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "cred", UID: types.UID("cred-uid"), Generation: 1, ResourceVersion: "1"},
		Spec: operatorv1alpha1.CredentialSpec{
			SecretRef: operatorv1alpha1.SecretKeyReference{Name: "secret", Key: "token"},
		},
	}
	snap := controller.DeclarationSnapshot{
		Ref:             controller.ObjectRef{Namespace: "ns", Kind: controller.KindCredential, Name: "cred", UID: "cred-uid", Generation: 1},
		ResourceVersion: "1",
		Credential:      cred,
	}
	if _, err := rec.ReconcileDeclaration(context.Background(), snap); err != nil {
		t.Fatalf("credential reconcile: %v", err)
	}
	admin.mu.Lock()
	firstRev := admin.credentials["ns/cred"].Meta.Revision
	admin.mu.Unlock()
	if _, err := rec.ReconcileDeclaration(context.Background(), snap); err != nil {
		t.Fatalf("credential dedupe reconcile: %v", err)
	}
	admin.mu.Lock()
	second := admin.credentials["ns/cred"]
	admin.mu.Unlock()
	if second.Meta.Revision != firstRev {
		t.Fatal("identical secret source UID/version/key must not rewrite credential")
	}

	// Changing definition revision freezes old binding against new selector refresh.
	pool.Annotations = map[string]string{
		discovery.AnnotationSource:   discovery.SourceKindSelector,
		discovery.AnnotationSelector: "app=new",
	}
	pool.Spec.Discovery = &adminv1.DiscoverySpec{BindingID: "bind-1", DefinitionRevision: "def-2"}
	pool.Spec.StaticEndpoints = nil
	_, err := rec.ReconcileDeclaration(context.Background(), controller.DeclarationSnapshot{
		Ref:         controller.ObjectRef{Namespace: "ns", Kind: controller.KindBackendPool, Name: "pool", UID: "pool-uid", Generation: 2},
		BackendPool: pool,
	})
	if !errors.Is(err, discovery.ErrBindingSourceFrozen) {
		t.Fatalf("expected frozen binding error, got %v", err)
	}
}

func TestFullRepairDueUsesClock(t *testing.T) {
	admin := newFakeAdmin()
	rec := controller.NewReconciler(admin, controller.Config{FullRepairEvery: time.Minute})
	clock := &fixedClock{t: time.Unix(100, 0).UTC()}
	rec.Clock = clock
	if !rec.FullRepairDue() {
		t.Fatal("expected initial full repair")
	}
	rec.MarkFullRepair()
	if rec.FullRepairDue() {
		t.Fatal("repair should not be due immediately")
	}
	clock.t = time.Unix(161, 0).UTC()
	if !rec.FullRepairDue() {
		t.Fatal("expected periodic full repair")
	}
}

func conditionTrue(eval status.Evaluation, condType string) bool {
	for _, condition := range eval.Conditions {
		if condition.Type == condType && condition.Status == metav1.ConditionTrue {
			return true
		}
	}
	return false
}

func conditionReason(eval status.Evaluation, condType, reason string) bool {
	for _, condition := range eval.Conditions {
		if condition.Type == condType && condition.Reason == reason {
			return true
		}
	}
	return false
}

func TestReceiptCannotAuthorizeForeignOrStaleDraft(t *testing.T) {
	for _, source := range []adminv1.Source{
		{Kind: "admin", ExternalID: "other"},
		{Kind: "crd", ExternalID: "other", Generation: "2"},
		{Kind: "crd", ExternalID: "entry-uid", Generation: "4"},
		{Kind: "crd", ExternalID: "entry-uid", Generation: "invalid"},
	} {
		admin := newFakeAdmin()
		prior := adminv1.ResourceMeta{Revision: "old", Source: source}
		admin.entries["ns/chat"] = adminv1.Entry{Meta: prior}
		rec := controller.NewReconciler(admin, controller.Config{})
		snapshot := controller.DeclarationSnapshot{
			Ref: controller.ObjectRef{Kind: controller.KindEntry, Namespace: "ns", Name: "chat", UID: "entry-uid", Generation: 3},
			Entry: &operatorv1alpha1.Entry{
				Spec:   operatorv1alpha1.EntrySpec{AuthMode: "trusted", EntrySpec: adminv1.EntrySpec{MatchMode: "by_path"}},
				Status: operatorv1alpha1.DeclarationStatus{AdminRevision: "old"},
			},
		}
		ev, err := rec.ReconcileDeclaration(t.Context(), snapshot)
		if err == nil || ev.Programmed || ev.AdminRevision != "" || admin.entries["ns/chat"].Meta != prior {
			t.Errorf("invalid source accepted or overwritten: %+v", source)
		}
	}
}
