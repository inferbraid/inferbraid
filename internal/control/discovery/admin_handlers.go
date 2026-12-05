// Package discovery Admin handlers expose authoritative binding, inventory,
// and observation operations without coupling the control plane to a specific
// HTTP router or data-plane implementation.
package discovery

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

const maxAdminBodyBytes = 4 << 20

// AuthorizeFunc authenticates the Admin grant and verifies its permission and
// namespace. The handler applies its release-group scope to the stored binding.
type AuthorizeFunc func(w http.ResponseWriter, r *http.Request, permission, namespace string) (AdminGrant, bool)

// AdminHandlers implements the HTTP-facing discovery surface.
type AdminHandlers struct {
	Authority *Authority
	Store     store.Store
	Authorize AuthorizeFunc
}

// AdminObservationResult is the observation acknowledgement body. It mirrors
// ObservationResult but stays at the Admin transport boundary.
type AdminObservationResult struct {
	RoundID          string             `json:"roundId"`
	PoolUID          string             `json:"poolUid"`
	WriterGeneration string             `json:"writerGeneration"`
	InventoryVersion string             `json:"inventoryVersion"`
	InventoryDigest  string             `json:"inventoryDigest"`
	FullInventory    bool               `json:"fullInventory,omitempty"`
	Endpoints        []adminv1.Endpoint `json:"endpoints,omitempty"`
}

// HandleListBindings lists authoritative partitions for one namespace and
// optional pool UID or pool name filter.
func (h *AdminHandlers) HandleListBindings(w http.ResponseWriter, r *http.Request) {
	namespace := normalizedNamespace(r.PathValue("ns"))
	grant, ok := h.authorized(w, r, adminv1.PermissionDiscoveryRead, namespace)
	if !ok {
		return
	}
	poolUID := strings.TrimSpace(r.URL.Query().Get("poolUid"))
	if poolUID == "" {
		poolName := strings.TrimSpace(r.URL.Query().Get("poolName"))
		if poolName != "" {
			uid, err := h.poolUID(r.Context(), namespace, poolName)
			if err != nil {
				writeDiscoveryError(w, err)
				return
			}
			poolUID = uid
		}
	}
	snapshots, err := h.Authority.List(r.Context(), namespace, poolUID, "")
	if err != nil {
		writeDiscoveryError(w, err)
		return
	}
	out := make([]adminv1.DiscoveryBinding, 0, len(snapshots))
	for _, snapshot := range snapshots {
		if err := h.checkBindingScope(r.Context(), snapshot, grant); errors.Is(err, errReleaseGroupForbidden) {
			continue
		} else if err != nil {
			writeDiscoveryError(w, err)
			return
		}
		out = append(out, adminv1.DiscoveryBinding{
			Namespace:        snapshot.Key.Namespace,
			PoolUID:          snapshot.Key.PoolUID,
			BindingID:        snapshot.Key.BindingID,
			WriterGeneration: strconv.FormatUint(snapshot.Writer.Generation, 10),
		})
	}
	writeDiscoveryJSON(w, http.StatusOK, map[string]any{"bindings": out})
}

// HandleSetWriter advances one binding's trusted writer generation.
func (h *AdminHandlers) HandleSetWriter(w http.ResponseWriter, r *http.Request) {
	namespace := normalizedNamespace(r.PathValue("ns"))
	grant, ok := h.authorized(w, r, adminv1.PermissionDiscoveryWrite, namespace)
	if !ok {
		return
	}
	var in adminv1.SetWriterRequest
	if !decodeDiscoveryJSON(w, r, &in) {
		return
	}
	ctx, key, err := h.authorizeMutation(r.Context(), namespace, r.PathValue("bindingId"), in.PoolUID, grant)
	if err != nil {
		writeDiscoveryError(w, err)
		return
	}
	expected, err := strconv.ParseUint(in.ExpectedGeneration, 10, 64)
	if err != nil {
		writeDiscoveryError(w, invalidDiscoveryArgument("invalid expectedGeneration"))
		return
	}
	if strings.TrimSpace(in.WriterID) == "" {
		writeDiscoveryError(w, invalidDiscoveryArgument("writerId is required"))
		return
	}
	lease, err := h.Authority.HandoffWriter(ctx, key, HandoffWriterRequest{
		ExpectedGeneration: expected, WriterID: in.WriterID,
	})
	if err != nil {
		writeDiscoveryError(w, err)
		return
	}
	writeDiscoveryJSON(w, http.StatusOK, adminv1.DiscoveryBinding{
		Namespace: namespace, PoolUID: key.PoolUID, BindingID: key.BindingID,
		WriterGeneration: strconv.FormatUint(lease.Generation, 10),
	})
}

// HandleReplaceEndpoints publishes a complete inventory. With an observation
// round ID it also acknowledges that round inside the same authoritative
// transaction; stale or mismatched rounds never extend the DP view.
func (h *AdminHandlers) HandleReplaceEndpoints(w http.ResponseWriter, r *http.Request) {
	namespace := normalizedNamespace(r.PathValue("ns"))
	grant, ok := h.authorized(w, r, adminv1.PermissionDiscoveryWrite, namespace)
	if !ok {
		return
	}
	var in adminv1.ReplaceEndpointsRequest
	if !decodeDiscoveryJSON(w, r, &in) {
		return
	}
	if in.ObservationRoundID != "" {
		if _, ok := h.authorized(w, r, adminv1.PermissionObservationClaim, namespace); !ok {
			return
		}
	}
	ctx, key, err := h.authorizeMutation(r.Context(), namespace, r.PathValue("bindingId"), in.PoolUID, grant)
	if err != nil {
		writeDiscoveryError(w, err)
		return
	}
	generation, err := strconv.ParseUint(in.WriterGeneration, 10, 64)
	if err != nil {
		writeDiscoveryError(w, invalidDiscoveryArgument("invalid writerGeneration"))
		return
	}
	version, err := strconv.ParseUint(in.InventoryVersion, 10, 64)
	if err != nil {
		writeDiscoveryError(w, invalidDiscoveryArgument("invalid inventoryVersion"))
		return
	}
	if in.Endpoints == nil {
		writeDiscoveryError(w, invalidDiscoveryArgument("endpoints must be a complete list"))
		return
	}
	var inventory Inventory
	if in.ObservationRoundID != "" {
		// The round's digest is computed from the authoritative endpoint set.
		// Admin clients send the complete set, so recompute the canonical digest
		// and let the authority validate it against the frozen round.
		candidate, buildErr := buildInventory(version, generation, fromAdminEndpoints(in.Endpoints), time.Now().UTC())
		if buildErr != nil {
			writeDiscoveryError(w, buildErr)
			return
		}
		ack, ackErr := h.Authority.AcknowledgeObservation(ctx, key, ObservationResult{
			RoundID:          in.ObservationRoundID,
			WriterGeneration: generation, InventoryVersion: version,
			InventoryDigest: candidate.Digest, FullInventory: true,
			Endpoints: fromAdminEndpoints(in.Endpoints),
		})
		if ackErr != nil {
			writeDiscoveryError(w, ackErr)
			return
		}
		inventory = ack.Inventory
	} else {
		inventory, err = h.Authority.ReplaceInventory(ctx, key, ReplaceInventoryRequest{
			WriterGeneration: generation, Version: version,
			Endpoints: fromAdminEndpoints(in.Endpoints),
		})
		if err != nil {
			writeDiscoveryError(w, err)
			return
		}
	}
	writeDiscoveryJSON(w, http.StatusOK, adminv1.EndpointInventory{
		BindingID:        key.BindingID,
		WriterGeneration: strconv.FormatUint(inventory.WriterGeneration, 10),
		InventoryVersion: strconv.FormatUint(inventory.Version, 10),
		Endpoints:        toAdminEndpoints(inventory.Endpoints),
	})
}

// HandleClaimObservation freezes one batch of pending DP refreshes.
func (h *AdminHandlers) HandleClaimObservation(w http.ResponseWriter, r *http.Request) {
	namespace := normalizedNamespace(r.PathValue("ns"))
	grant, ok := h.authorized(w, r, adminv1.PermissionObservationClaim, namespace)
	if !ok {
		return
	}
	var in adminv1.ClaimObservationRequest
	if !decodeDiscoveryJSON(w, r, &in) {
		return
	}
	ctx, key, err := h.authorizeMutation(r.Context(), namespace, r.PathValue("bindingId"), in.PoolUID, grant)
	if err != nil {
		writeDiscoveryError(w, err)
		return
	}
	generation, err := strconv.ParseUint(in.WriterGeneration, 10, 64)
	if err != nil {
		writeDiscoveryError(w, invalidDiscoveryArgument("invalid writerGeneration"))
		return
	}
	round, err := h.Authority.ClaimObservation(ctx, key, ClaimObservationRequest{
		ClaimID:          in.RequestID,
		WriterGeneration: generation,
	})
	if err != nil {
		writeDiscoveryError(w, err)
		return
	}
	snapshot, err := h.Authority.Snapshot(r.Context(), key)
	if err != nil {
		writeDiscoveryError(w, err)
		return
	}
	refreshIDs := make([]string, 0, len(round.Refreshes))
	for _, refresh := range round.Refreshes {
		refreshIDs = append(refreshIDs, refresh.RefreshID)
	}
	writeDiscoveryJSON(w, http.StatusOK, adminv1.ObservationClaim{
		RoundID: round.RoundID, RefreshIDs: refreshIDs,
		CurrentVersion: strconv.FormatUint(snapshot.Inventory.Version, 10),
	})
}

// HandleAcknowledgeObservation accepts a full observation result and returns
// the inventory that the DP may apply for the frozen refresh set.
func (h *AdminHandlers) HandleAcknowledgeObservation(w http.ResponseWriter, r *http.Request) {
	namespace := normalizedNamespace(r.PathValue("ns"))
	grant, ok := h.authorized(w, r, adminv1.PermissionObservationClaim, namespace)
	if !ok {
		return
	}
	var in AdminObservationResult
	if !decodeDiscoveryJSON(w, r, &in) {
		return
	}
	if in.FullInventory {
		if _, ok := h.authorized(w, r, adminv1.PermissionDiscoveryWrite, namespace); !ok {
			return
		}
	}
	ctx, key, err := h.authorizeMutation(r.Context(), namespace, r.PathValue("bindingId"), in.PoolUID, grant)
	if err != nil {
		writeDiscoveryError(w, err)
		return
	}
	generation, err := strconv.ParseUint(in.WriterGeneration, 10, 64)
	if err != nil {
		writeDiscoveryError(w, invalidDiscoveryArgument("invalid writerGeneration"))
		return
	}
	version, err := strconv.ParseUint(in.InventoryVersion, 10, 64)
	if err != nil {
		writeDiscoveryError(w, invalidDiscoveryArgument("invalid inventoryVersion"))
		return
	}
	ack, err := h.Authority.AcknowledgeObservation(ctx, key, ObservationResult{
		RoundID:          in.RoundID,
		WriterGeneration: generation, InventoryVersion: version,
		InventoryDigest: in.InventoryDigest, FullInventory: in.FullInventory,
		Endpoints: fromAdminEndpoints(in.Endpoints),
	})
	if err != nil {
		writeDiscoveryError(w, err)
		return
	}
	writeDiscoveryJSON(w, http.StatusOK, map[string]any{
		"roundId":    ack.RoundID,
		"refreshIds": refreshIDValues(ack.Refreshes),
		"inventory": adminv1.EndpointInventory{
			BindingID:        key.BindingID,
			WriterGeneration: strconv.FormatUint(ack.Inventory.WriterGeneration, 10),
			InventoryVersion: strconv.FormatUint(ack.Inventory.Version, 10),
			Endpoints:        toAdminEndpoints(ack.Inventory.Endpoints),
		},
	})
}

func (h *AdminHandlers) authorized(w http.ResponseWriter, r *http.Request, permission, namespace string) (AdminGrant, bool) {
	if h.Authorize == nil {
		writeDiscoveryError(w, fmt.Errorf("admin discovery: authorizer is not configured"))
		return AdminGrant{}, false
	}
	return h.Authorize(w, r, permission, namespace)
}

func (h *AdminHandlers) resolveBinding(ctx context.Context, namespace, bindingID, poolUID string) (BindingKey, error) {
	if bindingID == "" {
		return BindingKey{}, invalidDiscoveryArgument("bindingId is required")
	}
	if poolUID != "" {
		return BindingKey{Namespace: namespace, PoolUID: poolUID, BindingID: bindingID}, nil
	}
	snapshots, err := h.Authority.List(ctx, namespace, "", "")
	if err != nil {
		return BindingKey{}, err
	}
	var match BindingKey
	for _, snapshot := range snapshots {
		if snapshot.Key.BindingID == bindingID {
			if match.PoolUID != "" {
				return BindingKey{}, invalidDiscoveryArgument("poolUid is required when bindingId is ambiguous")
			}
			match = snapshot.Key
		}
	}
	if match.PoolUID != "" {
		return match, nil
	}
	return BindingKey{}, fmt.Errorf("%w: %s", store.ErrNotFound, bindingID)
}

func (h *AdminHandlers) poolUID(ctx context.Context, namespace, poolName string) (string, error) {
	if h.Store == nil {
		return "", store.ErrNotSupported
	}
	object, err := h.Store.Snapshot(ctx, store.Key{
		Namespace: namespace, Kind: "BackendPool", Name: poolName,
	})
	if err != nil {
		return "", err
	}
	var pool adminv1.BackendPool
	if err := json.Unmarshal(object.Payload, &pool); err != nil {
		return "", fmt.Errorf("admin discovery: decode pool: %w", err)
	}
	if pool.Meta.UID == "" {
		return "", invalidDiscoveryArgument("pool has no UID")
	}
	return pool.Meta.UID, nil
}

// List returns authoritative snapshots for a namespace with optional filters.
func (a *Authority) List(ctx context.Context, namespace, poolUID, poolName string) ([]Snapshot, error) {
	if a == nil || a.store == nil {
		return nil, store.ErrNotSupported
	}
	if namespace == "" {
		return nil, invalidDiscoveryArgument("namespace is required")
	}
	if poolName != "" {
		uid, err := poolUIDFromStore(ctx, a.store, namespace, poolName)
		if err != nil {
			return nil, err
		}
		if poolUID != "" && poolUID != uid {
			return nil, nil
		}
		poolUID = uid
	}
	lister, ok := a.store.(store.Lister)
	if !ok {
		return nil, store.ErrNotSupported
	}
	objects, err := lister.List(ctx, store.ListFilter{Namespace: namespace, Kind: "discovery_partition"})
	if err != nil {
		return nil, err
	}
	snapshots := make([]Snapshot, 0, len(objects))
	for _, object := range objects {
		key, err := bindingKeyFromStoreKey(object.Key)
		if err != nil {
			return nil, err
		}
		state, err := decodeState(key, object.Payload)
		if err != nil {
			return nil, err
		}
		if poolUID != "" && key.PoolUID != poolUID {
			continue
		}
		snapshots = append(snapshots, snapshotOf(state))
	}
	return snapshots, nil
}

func bindingKeyFromStoreKey(key store.Key) (BindingKey, error) {
	parts := strings.Split(key.Name, ".")
	if len(parts) != 2 {
		return BindingKey{}, fmt.Errorf("admin discovery: malformed binding key")
	}
	poolUID, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return BindingKey{}, fmt.Errorf("admin discovery: malformed pool UID: %w", err)
	}
	bindingID, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return BindingKey{}, fmt.Errorf("admin discovery: malformed binding ID: %w", err)
	}
	return BindingKey{
		Namespace: key.Namespace, PoolUID: string(poolUID), BindingID: string(bindingID),
	}, nil
}

func poolUIDFromStore(ctx context.Context, st store.Store, namespace, poolName string) (string, error) {
	object, err := st.Snapshot(ctx, store.Key{Namespace: namespace, Kind: "BackendPool", Name: poolName})
	if err != nil {
		return "", err
	}
	var pool adminv1.BackendPool
	if err := json.Unmarshal(object.Payload, &pool); err != nil {
		return "", fmt.Errorf("admin discovery: decode pool: %w", err)
	}
	return pool.Meta.UID, nil
}

func refreshIDValues(refreshes []RefreshRegistration) []string {
	out := make([]string, 0, len(refreshes))
	for _, refresh := range refreshes {
		out = append(out, refresh.RefreshID)
	}
	return out
}

func fromAdminEndpoints(in []adminv1.Endpoint) []Endpoint {
	out := make([]Endpoint, 0, len(in))
	for _, endpoint := range in {
		out = append(out, Endpoint{
			ID: endpoint.ID, InstanceGeneration: endpoint.Generation, Address: endpoint.Address,
		})
	}
	return out
}

func toAdminEndpoints(in []Endpoint) []adminv1.Endpoint {
	out := make([]adminv1.Endpoint, 0, len(in))
	for _, endpoint := range in {
		out = append(out, adminv1.Endpoint{
			ID: endpoint.ID, Generation: endpoint.InstanceGeneration, Address: endpoint.Address,
			Selectable: true,
		})
	}
	return out
}

func normalizedNamespace(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return adminv1.DefaultNamespace
	}
	return value
}

func decodeDiscoveryJSON(w http.ResponseWriter, r *http.Request, out any) bool {
	decoder := json.NewDecoder(io.LimitReader(r.Body, maxAdminBodyBytes))
	if err := decoder.Decode(out); err != nil {
		writeDiscoveryError(w, invalidDiscoveryArgument("invalid JSON body"))
		return false
	}
	return true
}

func writeDiscoveryJSON(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(value)
}

type argumentError struct{ message string }

func (e *argumentError) Error() string { return e.message }

func invalidDiscoveryArgument(message string) error { return &argumentError{message: message} }

func writeDiscoveryError(w http.ResponseWriter, err error) {
	apiErr := &adminv1.APIError{Code: adminv1.ErrorInvalidArgument, Status: http.StatusBadRequest, Message: err.Error()}
	switch {
	case errors.Is(err, ErrWriterForbidden), errors.Is(err, errReleaseGroupForbidden):
		apiErr.Code, apiErr.Status = adminv1.ErrorForbidden, http.StatusForbidden
	case errors.Is(err, store.ErrNotFound):
		apiErr.Code, apiErr.Status = adminv1.ErrorNotFound, http.StatusNotFound
	case errors.Is(err, store.ErrNotSupported):
		apiErr.Code, apiErr.Status = adminv1.ErrorDependencyUnsatisfied, http.StatusUnprocessableEntity
	case errors.Is(err, ErrRetired):
		apiErr.Code, apiErr.Status = adminv1.ErrorConflict, http.StatusConflict
	case errors.Is(err, store.ErrConflict), errors.Is(err, ErrStaleWriter), errors.Is(err, ErrStaleInventory),
		errors.Is(err, ErrInventoryMismatch), errors.Is(err, ErrRoundInvalidated):
		apiErr.Code, apiErr.Status = adminv1.ErrorPreconditionMismatch, http.StatusPreconditionFailed
	case errors.Is(err, ErrQueueFull), errors.Is(err, ErrTooManyInFlight), errors.Is(err, ErrNoPendingRefresh):
		apiErr.Code, apiErr.Status = adminv1.ErrorDependencyUnsatisfied, http.StatusUnprocessableEntity
	default:
		if _, ok := errors.AsType[*argumentError](err); !ok {
			apiErr.Code, apiErr.Status = adminv1.ErrorUnavailable, http.StatusInternalServerError
		}
	}
	writeDiscoveryJSON(w, apiErr.Status, apiErr)
}
