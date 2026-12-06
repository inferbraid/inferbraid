package discovery_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/operator/internal/discovery"
)

type fakeAdminDiscovery struct {
	mu           sync.Mutex
	writerCalls  int
	replaceCalls int
	claimCalls   int
	lastReplace  adminv1.ReplaceEndpointsRequest
	claim        adminv1.ObservationClaim
	claimErr     error
	replaceErr   error
}

func (f *fakeAdminDiscovery) ListDiscoveryBindings(context.Context, string, string, string) ([]adminv1.DiscoveryBinding, error) {
	return nil, nil
}

func (f *fakeAdminDiscovery) SetDiscoveryWriter(
	_ context.Context,
	namespace, bindingID string,
	in adminv1.SetWriterRequest,
) (adminv1.DiscoveryBinding, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writerCalls++
	generation := in.ExpectedGeneration
	if generation == "" {
		generation = "1"
	} else {
		generation = generation + "+1"
	}
	return adminv1.DiscoveryBinding{
		Namespace: namespace, PoolUID: in.PoolUID, BindingID: bindingID, WriterGeneration: generation,
	}, nil
}

func (f *fakeAdminDiscovery) ReplaceEndpoints(
	_ context.Context,
	_, _ string,
	in adminv1.ReplaceEndpointsRequest,
) (adminv1.EndpointInventory, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replaceCalls++
	f.lastReplace = in
	if f.replaceErr != nil {
		return adminv1.EndpointInventory{}, f.replaceErr
	}
	return adminv1.EndpointInventory{
		BindingID:        "bind-1",
		WriterGeneration: in.WriterGeneration,
		InventoryVersion: in.InventoryVersion,
		Endpoints:        in.Endpoints,
	}, nil
}

func (f *fakeAdminDiscovery) ClaimObservation(
	context.Context, string, string, adminv1.ClaimObservationRequest,
) (adminv1.ObservationClaim, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claimCalls++
	if f.claimErr != nil {
		return adminv1.ObservationClaim{}, f.claimErr
	}
	return f.claim, nil
}

func TestCoordinatorFreezesOldBindingSource(t *testing.T) {
	coord := discovery.NewCoordinator(&fakeAdminDiscovery{}, "operator-1")
	key := discovery.BindingKey{Namespace: "ns", PoolUID: "pool-uid", BindingID: "bind-1"}
	oldSource := discovery.Source{Kind: discovery.SourceKindSelector, Selector: map[string]string{"app": "old"}, DefinitionRevision: "1"}
	newSource := discovery.Source{Kind: discovery.SourceKindSelector, Selector: map[string]string{"app": "new"}, DefinitionRevision: "2"}
	if err := coord.EnsureBinding(key, oldSource, true); err != nil {
		t.Fatalf("EnsureBinding(old): %v", err)
	}
	if err := coord.EnsureBinding(key, newSource, false); !errors.Is(err, discovery.ErrBindingSourceFrozen) {
		t.Fatalf("EnsureBinding(new) = %v, want ErrBindingSourceFrozen", err)
	}
}

func TestCoordinatorClaimRequiresAuthoritativeOrFreshObserve(t *testing.T) {
	admin := &fakeAdminDiscovery{claim: adminv1.ObservationClaim{RoundID: "round-1", CurrentVersion: "1"}}
	coord := discovery.NewCoordinator(admin, "operator-1")
	key := discovery.BindingKey{Namespace: "ns", PoolUID: "pool-uid", BindingID: "bind-1"}
	if err := coord.EnsureBinding(key, discovery.Source{Kind: discovery.SourceKindStatic, DefinitionRevision: "1"}, false); err != nil {
		t.Fatalf("EnsureBinding: %v", err)
	}

	// First publish establishes authoritative cache at version 1.
	if _, err := coord.SyncInventory(context.Background(), key, []discovery.ObservedEndpoint{{
		ID: "ep-1", Generation: "g1", Address: "10.0.0.1:80", Selectable: true, AddressMode: discovery.AddressModePerReplica,
	}}); err != nil {
		t.Fatalf("SyncInventory: %v", err)
	}

	// Keepalive-only cache must not satisfy a new claim.
	coord.MarkKeepaliveOnly(key)
	if _, err := coord.ClaimAndObserve(context.Background(), key, "req-1", nil); !errors.Is(err, discovery.ErrStaleCache) {
		t.Fatalf("ClaimAndObserve keepalive = %v, want ErrStaleCache", err)
	}

	admin.claim = adminv1.ObservationClaim{RoundID: "round-2", CurrentVersion: "1"}
	got, err := coord.ClaimAndObserve(context.Background(), key, "req-2", func(adminv1.ObservationClaim) ([]discovery.ObservedEndpoint, error) {
		return []discovery.ObservedEndpoint{{
			ID: "ep-1", Generation: "g1", Address: "10.0.0.1:80", Selectable: true, AddressMode: discovery.AddressModePerReplica,
		}}, nil
	})
	if err != nil || admin.lastReplace.ObservationRoundID != "round-2" {
		t.Fatalf("ClaimAndObserve fresh = %#v err=%v replace=%#v", got, err, admin.lastReplace)
	}
}

func TestSecretDeduperSkipsUnchangedSourceGenerationAndKey(t *testing.T) {
	deduper := discovery.NewSecretDeduper()
	key := discovery.SecretWriteKey{
		SourceUID: "cred-uid", SourceGeneration: 1, SecretName: "secret", SecretKey: "token",
	}
	material := []byte("super-secret")
	if !deduper.ShouldWrite(key, material) {
		t.Fatal("first write should proceed")
	}
	deduper.Remember(key, material)
	if deduper.ShouldWrite(key, material) {
		t.Fatal("identical source generation, Secret key, and material must be skipped")
	}
	key.SourceGeneration = 2
	if !deduper.ShouldWrite(key, material) {
		t.Fatal("new declaration generation must write")
	}
}
