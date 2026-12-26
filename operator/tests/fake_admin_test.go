package tests_test

import (
	"context"
	"sync"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/operator/adminclient"
)

type suiteAdmin struct {
	mu        sync.Mutex
	entries   map[string]adminv1.Entry
	releases  map[string]adminv1.Release
	writers   map[string]string
	inventory map[string]adminv1.EndpointInventory
}

func newSuiteAdmin() *suiteAdmin {
	return &suiteAdmin{
		entries:   map[string]adminv1.Entry{},
		releases:  map[string]adminv1.Release{},
		writers:   map[string]string{},
		inventory: map[string]adminv1.EndpointInventory{},
	}
}

func (f *suiteAdmin) PutEntryWithAuthMode(_ context.Context, namespace, name, _ string, spec adminv1.EntrySpec, authMode string) (adminv1.Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	entry := adminv1.Entry{
		Meta:     adminv1.ResourceMeta{Namespace: namespace, Name: name, UID: "admin-" + name, Revision: "rev-1", Source: adminv1.Source{Kind: "crd", ExternalID: "uid-entry", Generation: "1"}},
		Spec:     spec,
		AuthMode: authMode,
	}
	f.entries[namespace+"/"+name] = entry
	return entry, nil
}

func (f *suiteAdmin) GetEntry(_ context.Context, namespace, name string) (adminv1.Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	entry, ok := f.entries[namespace+"/"+name]
	if !ok {
		return adminv1.Entry{}, &adminv1.APIError{Code: adminv1.ErrorNotFound, Status: 404}
	}
	return entry, nil
}

func (f *suiteAdmin) DeleteEntry(context.Context, string, string, string) error { return nil }

func (f *suiteAdmin) PutRoute(context.Context, string, string, string, string, adminv1.ModelRouteSpec) (adminv1.ModelRoute, error) {
	return adminv1.ModelRoute{}, nil
}
func (f *suiteAdmin) GetRoute(context.Context, string, string, string) (adminv1.ModelRoute, error) {
	return adminv1.ModelRoute{}, &adminv1.APIError{Code: adminv1.ErrorNotFound, Status: 404}
}
func (f *suiteAdmin) DeleteRoute(context.Context, string, string, string, string) error { return nil }

func (f *suiteAdmin) PutPool(context.Context, string, string, string, adminv1.BackendPoolSpec) (adminv1.BackendPool, error) {
	return adminv1.BackendPool{}, nil
}
func (f *suiteAdmin) GetPool(context.Context, string, string) (adminv1.BackendPool, error) {
	return adminv1.BackendPool{}, &adminv1.APIError{Code: adminv1.ErrorNotFound, Status: 404}
}
func (f *suiteAdmin) DeletePool(context.Context, string, string, string) error { return nil }

func (f *suiteAdmin) PutPluginVersion(context.Context, string, string, string, string, adminv1.PluginVersionSpec) (adminv1.PluginVersion, error) {
	return adminv1.PluginVersion{}, nil
}
func (f *suiteAdmin) GetPluginVersion(context.Context, string, string, string) (adminv1.PluginVersion, error) {
	return adminv1.PluginVersion{}, &adminv1.APIError{Code: adminv1.ErrorNotFound, Status: 404}
}
func (f *suiteAdmin) DeletePluginVersion(context.Context, string, string, string, string) error {
	return nil
}

func (f *suiteAdmin) PutCredential(context.Context, string, string, string, adminv1.CredentialWrite) (adminv1.Credential, error) {
	return adminv1.Credential{}, nil
}
func (f *suiteAdmin) GetCredential(context.Context, string, string) (adminv1.Credential, error) {
	return adminv1.Credential{}, &adminv1.APIError{Code: adminv1.ErrorNotFound, Status: 404}
}
func (f *suiteAdmin) DeleteCredential(context.Context, string, string, string) error { return nil }

func (f *suiteAdmin) GetReleaseInventory(context.Context, string) (adminclient.ReleaseInventory, error) {
	return adminclient.ReleaseInventory{WriterGeneration: []byte("1"), Objects: []adminv1.ResourceSelection{{Namespace: "demo", Kind: "Entry", Name: "edge", Revision: "rev-1"}}}, nil
}
func (f *suiteAdmin) GetReleaseByRequest(ctx context.Context, group, id string) (adminv1.Release, error) {
	return f.GetRelease(ctx, "rel-"+id)
}
func (f *suiteAdmin) CreateInventoryRelease(_ context.Context, req adminclient.InventoryReleaseRequest) (adminv1.Release, error) {
	in := req.ReleaseRequest
	f.mu.Lock()
	defer f.mu.Unlock()
	if existing, ok := f.releases["rel-"+in.RequestID]; ok {
		return existing, nil
	}
	release := adminv1.Release{
		ID: "rel-" + in.RequestID, RequestID: in.RequestID, ReleaseGroup: in.ReleaseGroup,
		BaseRevision: in.BaseRevision, CandidateRevision: "cand-1", State: "Committed",
		Members: []adminv1.ReleaseMemberStatus{
			{InstanceID: "dp-a", AppliedRevision: ""},
			{InstanceID: "dp-b", AppliedRevision: ""},
		},
	}
	f.releases[release.ID] = release
	return release, nil
}

func (f *suiteAdmin) GetRelease(_ context.Context, id string) (adminv1.Release, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	release, ok := f.releases[id]
	if !ok {
		return adminv1.Release{}, &adminv1.APIError{Code: adminv1.ErrorNotFound, Status: 404}
	}
	return release, nil
}

func (f *suiteAdmin) GetStatus(context.Context) (adminv1.Status, error) { return adminv1.Status{}, nil }

func (f *suiteAdmin) ListDiscoveryBindings(context.Context, string, string, string) ([]adminv1.DiscoveryBinding, error) {
	return nil, nil
}

func (f *suiteAdmin) SetDiscoveryWriter(_ context.Context, namespace, bindingID string, in adminv1.SetWriterRequest) (adminv1.DiscoveryBinding, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writers[bindingID] = "1"
	return adminv1.DiscoveryBinding{
		Namespace: namespace, PoolUID: in.PoolUID, BindingID: bindingID, WriterGeneration: "1",
	}, nil
}

func (f *suiteAdmin) ReplaceEndpoints(_ context.Context, _, bindingID string, in adminv1.ReplaceEndpointsRequest) (adminv1.EndpointInventory, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	inv := adminv1.EndpointInventory{
		BindingID: bindingID, WriterGeneration: in.WriterGeneration,
		InventoryVersion: in.InventoryVersion, Endpoints: in.Endpoints,
	}
	f.inventory[bindingID] = inv
	return inv, nil
}

func (f *suiteAdmin) ClaimObservation(context.Context, string, string, adminv1.ClaimObservationRequest) (adminv1.ObservationClaim, error) {
	return adminv1.ObservationClaim{}, nil
}
