package discovery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"sync"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
)

// AdminDiscovery is the Admin surface used by the discovery coordinator.
// Implementations must never log credential plaintext; endpoint payloads are
// inventory metadata only.
type AdminDiscovery interface {
	ListDiscoveryBindings(ctx context.Context, namespace, poolUID, poolName string) ([]adminv1.DiscoveryBinding, error)
	SetDiscoveryWriter(ctx context.Context, namespace, bindingID string, in adminv1.SetWriterRequest) (adminv1.DiscoveryBinding, error)
	ReplaceEndpoints(ctx context.Context, namespace, bindingID string, in adminv1.ReplaceEndpointsRequest) (adminv1.EndpointInventory, error)
	ClaimObservation(ctx context.Context, namespace, bindingID string, in adminv1.ClaimObservationRequest) (adminv1.ObservationClaim, error)
}

var (
	// ErrBindingSourceFrozen rejects refreshing an old binding under a new selector.
	ErrBindingSourceFrozen = errors.New("discovery: binding source is frozen while referenced")
	// ErrStaleCache rejects extending endpoint validity from keepalive-only cache.
	ErrStaleCache = errors.New("discovery: cached progress does not cover claimed observation")
)

// Coordinator owns writer handoff, Ready inventory publish, and observation
// claim/ack for immutable (Pool UID, bindingID) partitions.
type Coordinator struct {
	Admin    AdminDiscovery
	WriterID string

	mu       sync.Mutex
	bindings map[BindingKey]*bindingState
}

type bindingState struct {
	source             Source
	frozen             bool
	writerGeneration   string
	inventoryVersion   string
	inventoryDigest    string
	endpoints          []ObservedEndpoint
	lastClaimRoundID   string
	lastClaimVersion   string
	authoritativeAfter bool
}

// NewCoordinator constructs an empty discovery coordinator.
func NewCoordinator(admin AdminDiscovery, writerID string) *Coordinator {
	return &Coordinator{
		Admin:    admin,
		WriterID: writerID,
		bindings: map[BindingKey]*bindingState{},
	}
}

// EnsureBinding registers or freezes the discovery Source for a binding.
// When freeze is true (binding still referenced), later EnsureBinding calls
// with a different Source return ErrBindingSourceFrozen instead of refreshing
// under the new selector.
func (c *Coordinator) EnsureBinding(key BindingKey, source Source, freeze bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	state, ok := c.bindings[key]
	if !ok {
		c.bindings[key] = &bindingState{source: source, frozen: freeze}
		return nil
	}
	if !sameSource(state.source, source) {
		// Old bindings that remain referenced (or are being frozen because the
		// definition revision moved) must keep their original selector.
		if state.frozen || freeze {
			state.frozen = true
			return fmt.Errorf("%w: pool=%s binding=%s", ErrBindingSourceFrozen, key.PoolUID, key.BindingID)
		}
		state.source = source
		return nil
	}
	if freeze {
		state.frozen = true
	}
	return nil
}

// SourceOf returns the frozen or current Source for a binding.
func (c *Coordinator) SourceOf(key BindingKey) (Source, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	state, ok := c.bindings[key]
	if !ok {
		return Source{}, false
	}
	return state.source, true
}

// SyncInventory ensures writer ownership and replaces Ready inventory when the
// observed set changed. Explicit empty inventories are published.
func (c *Coordinator) SyncInventory(
	ctx context.Context,
	key BindingKey,
	endpoints []ObservedEndpoint,
) (adminv1.EndpointInventory, error) {
	if err := c.ensureWriter(ctx, key); err != nil {
		return adminv1.EndpointInventory{}, err
	}

	c.mu.Lock()
	state := c.bindings[key]
	generation := state.writerGeneration
	currentVersion := state.inventoryVersion
	version := nextInventoryVersion(currentVersion)
	digest := inventoryDigest(endpoints)
	unchanged := digest == state.inventoryDigest && len(endpoints) == len(state.endpoints)
	cachedEndpoints := append([]ObservedEndpoint(nil), state.endpoints...)
	c.mu.Unlock()
	if unchanged {
		return adminv1.EndpointInventory{
			BindingID:        key.BindingID,
			WriterGeneration: generation,
			InventoryVersion: currentVersion,
			Endpoints:        ToAdminEndpoints(cachedEndpoints),
		}, nil
	}

	inventory, err := c.Admin.ReplaceEndpoints(ctx, key.Namespace, key.BindingID, adminv1.ReplaceEndpointsRequest{
		PoolUID:          key.PoolUID,
		WriterGeneration: generation,
		InventoryVersion: version,
		Endpoints:        ToAdminEndpoints(endpoints),
	})
	if err != nil {
		return adminv1.EndpointInventory{}, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	state = c.bindings[key]
	state.inventoryVersion = inventory.InventoryVersion
	if state.inventoryVersion == "" {
		state.inventoryVersion = version
	}
	state.inventoryDigest = digest
	state.endpoints = append([]ObservedEndpoint(nil), endpoints...)
	state.authoritativeAfter = true
	state.writerGeneration = firstNonEmpty(inventory.WriterGeneration, generation)
	return inventory, nil
}

// ClaimAndObserve claims an observation round and either publishes an
// authoritative inventory or reuses cached progress that provably covers the
// claim. Keepalive-only / stale cache does not extend validity.
func (c *Coordinator) ClaimAndObserve(
	ctx context.Context,
	key BindingKey,
	requestID string,
	observe func(claim adminv1.ObservationClaim) ([]ObservedEndpoint, error),
) (adminv1.EndpointInventory, error) {
	if err := c.ensureWriter(ctx, key); err != nil {
		return adminv1.EndpointInventory{}, err
	}

	c.mu.Lock()
	state := c.bindings[key]
	generation := state.writerGeneration
	cachedVersion := state.inventoryVersion
	cachedDigest := state.inventoryDigest
	cachedEndpoints := append([]ObservedEndpoint(nil), state.endpoints...)
	authoritative := state.authoritativeAfter
	c.mu.Unlock()

	claim, err := c.Admin.ClaimObservation(ctx, key.Namespace, key.BindingID, adminv1.ClaimObservationRequest{
		PoolUID:          key.PoolUID,
		WriterGeneration: generation,
		RequestID:        requestID,
	})
	if err != nil {
		return adminv1.EndpointInventory{}, err
	}
	if claim.RoundID == "" {
		return adminv1.EndpointInventory{
			BindingID:        key.BindingID,
			WriterGeneration: generation,
			InventoryVersion: cachedVersion,
			Endpoints:        ToAdminEndpoints(cachedEndpoints),
		}, nil
	}

	// Cached progress may satisfy the claim only when it is authoritative for
	// the claimed current version. Old keepalive cache never extends.
	if authoritative && claim.CurrentVersion != "" && claim.CurrentVersion == cachedVersion && cachedDigest != "" {
		inventory, err := c.Admin.ReplaceEndpoints(ctx, key.Namespace, key.BindingID, adminv1.ReplaceEndpointsRequest{
			PoolUID:            key.PoolUID,
			WriterGeneration:   generation,
			InventoryVersion:   cachedVersion,
			Endpoints:          ToAdminEndpoints(cachedEndpoints),
			ObservationRoundID: claim.RoundID,
		})
		if err != nil {
			return adminv1.EndpointInventory{}, err
		}
		c.mu.Lock()
		state = c.bindings[key]
		state.lastClaimRoundID = claim.RoundID
		state.lastClaimVersion = cachedVersion
		c.mu.Unlock()
		return inventory, nil
	}

	if observe == nil {
		return adminv1.EndpointInventory{}, ErrStaleCache
	}
	endpoints, err := observe(claim)
	if err != nil {
		return adminv1.EndpointInventory{}, err
	}
	version := nextInventoryVersion(cachedVersion)
	inventory, err := c.Admin.ReplaceEndpoints(ctx, key.Namespace, key.BindingID, adminv1.ReplaceEndpointsRequest{
		PoolUID:            key.PoolUID,
		WriterGeneration:   generation,
		InventoryVersion:   version,
		Endpoints:          ToAdminEndpoints(endpoints),
		ObservationRoundID: claim.RoundID,
	})
	if err != nil {
		return adminv1.EndpointInventory{}, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	state = c.bindings[key]
	state.endpoints = append([]ObservedEndpoint(nil), endpoints...)
	state.inventoryVersion = firstNonEmpty(inventory.InventoryVersion, version)
	state.inventoryDigest = inventoryDigest(endpoints)
	state.authoritativeAfter = true
	state.lastClaimRoundID = claim.RoundID
	state.lastClaimVersion = state.inventoryVersion
	state.writerGeneration = firstNonEmpty(inventory.WriterGeneration, generation)
	return inventory, nil
}

// MarkKeepaliveOnly marks cached inventory as insufficient for future claims.
func (c *Coordinator) MarkKeepaliveOnly(key BindingKey) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if state, ok := c.bindings[key]; ok {
		state.authoritativeAfter = false
	}
}

func (c *Coordinator) ensureWriter(ctx context.Context, key BindingKey) error {
	c.mu.Lock()
	state, ok := c.bindings[key]
	if !ok {
		c.mu.Unlock()
		return fmt.Errorf("discovery binding %s/%s is not registered", key.PoolUID, key.BindingID)
	}
	expected := state.writerGeneration
	c.mu.Unlock()

	binding, err := c.Admin.SetDiscoveryWriter(ctx, key.Namespace, key.BindingID, adminv1.SetWriterRequest{
		PoolUID:            key.PoolUID,
		ExpectedGeneration: expected,
		WriterID:           c.WriterID,
	})
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	state = c.bindings[key]
	state.writerGeneration = firstNonEmpty(binding.WriterGeneration, expected, "1")
	return nil
}

func sameSource(left, right Source) bool {
	if left.Kind != right.Kind ||
		left.Namespace != right.Namespace ||
		left.ServiceName != right.ServiceName ||
		left.PortName != right.PortName ||
		left.PortNumber != right.PortNumber ||
		left.AddressMode != right.AddressMode ||
		left.PDGroupKey != right.PDGroupKey ||
		left.DefinitionRevision != right.DefinitionRevision {
		return false
	}
	return mapsEqual(left.Selector, right.Selector) &&
		mapsEqual(left.Prefill, right.Prefill) &&
		mapsEqual(left.Decode, right.Decode)
}

func mapsEqual(left, right map[string]string) bool {
	if len(left) != len(right) {
		return false
	}
	for key, value := range left {
		if right[key] != value {
			return false
		}
	}
	return true
}

func inventoryDigest(endpoints []ObservedEndpoint) string {
	type row struct {
		ID, Generation, Address string
		Selectable              bool
		Mode                    string
	}
	rows := make([]row, 0, len(endpoints))
	for _, endpoint := range endpoints {
		rows = append(rows, row{
			ID: endpoint.ID, Generation: endpoint.Generation, Address: endpoint.Address,
			Selectable: endpoint.Selectable, Mode: endpoint.AddressMode,
		})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	sum := sha256.New()
	for _, row := range rows {
		_, _ = fmt.Fprintf(sum, "%s|%s|%s|%t|%s\n", row.ID, row.Generation, row.Address, row.Selectable, row.Mode)
	}
	return hex.EncodeToString(sum.Sum(nil))
}

func nextInventoryVersion(current string) string {
	if current == "" {
		return "1"
	}
	value, err := strconv.ParseInt(current, 10, 64)
	if err != nil {
		return current + ".1"
	}
	return strconv.FormatInt(value+1, 10)
}
