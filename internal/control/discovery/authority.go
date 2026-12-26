package discovery

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"time"

	"github.com/inferbraid/inferbraid/sdk/go/store"
)

const (
	defaultMaxPendingRefreshes = 1024
	defaultMaxRefreshBatch     = 128
	defaultMaxInFlightRounds   = 8
)

type refreshStatus string

const (
	refreshPending      refreshStatus = "pending"
	refreshClaimed      refreshStatus = "claimed"
	refreshAcknowledged refreshStatus = "acknowledged"
	refreshInvalidated  refreshStatus = "invalidated"
)

type refreshRecord struct {
	Registration RefreshRegistration `json:"registration"`
	Status       refreshStatus       `json:"status"`
	RoundID      string              `json:"roundId,omitempty"`
	RegisteredAt time.Time           `json:"registeredAt"`
}

type observationRoundRecord struct {
	Round        ObservationRound `json:"round"`
	WriterID     string           `json:"writerId"`
	Invalidated  bool             `json:"invalidated,omitempty"`
	Acknowledged *ObservationAck  `json:"acknowledged,omitempty"`
}

type partitionState struct {
	Key           BindingKey                         `json:"key"`
	Definition    Definition                         `json:"definition"`
	StateRevision uint64                             `json:"stateRevision"`
	Writer        WriterLease                        `json:"writer"`
	Inventory     Inventory                          `json:"inventory"`
	ScopeRevision uint64                             `json:"scopeRevision,omitempty"`
	References    map[string]Reference               `json:"references"`
	Pending       []string                           `json:"pending"`
	Refreshes     map[string]*refreshRecord          `json:"refreshes"`
	Rounds        map[string]*observationRoundRecord `json:"rounds"`
	Claims        map[string]string                  `json:"claims"`
	NextRound     uint64                             `json:"nextRound"`
	Retired       bool                               `json:"retired"`
}

// Authority provides Admin-facing binding operations and data-plane refresh
// registration over the authoritative Store SPI.
type Authority struct {
	store   store.Store
	options Options
}

// NewAuthority creates a discovery authority. State is loaded transactionally
// for every operation so multiple control-plane replicas share the same CAS
// and observation-round decisions.
func NewAuthority(st store.Store, options Options) *Authority {
	if options.MaxPendingRefreshes <= 0 {
		options.MaxPendingRefreshes = defaultMaxPendingRefreshes
	}
	if options.MaxRefreshBatch <= 0 {
		options.MaxRefreshBatch = defaultMaxRefreshBatch
	}
	if options.MaxInFlightRounds <= 0 {
		options.MaxInFlightRounds = defaultMaxInFlightRounds
	}
	if options.RefreshTTL <= 0 {
		options.RefreshTTL = 2 * time.Minute
	}
	if options.ClaimTTL <= 0 {
		options.ClaimTTL = 20 * time.Second
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	return &Authority{store: st, options: options}
}

// CreateBinding creates one immutable (Pool UID, binding ID) partition.
// Repeating the same definition is idempotent; a retired partition remains a
// tombstone and cannot be resurrected by rollback.
func (a *Authority) CreateBinding(ctx context.Context, key BindingKey, definition Definition) error {
	if err := validateBindingKey(key); err != nil {
		return err
	}
	if definition.Source == "" {
		return fmt.Errorf("discovery: empty definition source")
	}
	definition.Selector = maps.Clone(definition.Selector)
	if a.store == nil {
		return store.ErrNotSupported
	}
	return a.store.Txn(ctx, func(tx store.Txn) error {
		object, err := tx.Get(ctx, stateKey(key))
		switch {
		case err == nil:
			state, err := decodeState(key, object.Payload)
			if err != nil {
				return err
			}
			if state.Retired {
				return ErrRetired
			}
			if !reflect.DeepEqual(state.Definition, definition) {
				return store.ErrConflict
			}
			return nil
		case errors.Is(err, store.ErrNotFound):
			state := newPartitionState(key, definition)
			payload, err := json.Marshal(state)
			if err != nil {
				return fmt.Errorf("discovery: encode partition: %w", err)
			}
			return tx.Put(ctx, store.Object{
				Key:      stateKey(key),
				Revision: strconv.FormatUint(state.StateRevision, 10),
				Payload:  payload,
			}, "")
		default:
			return err
		}
	})
}

// AcknowledgedForSession returns all observation acknowledgements in this
// partition that include refresh registrations belonging to the given data-plane
// instance and control session generation.
func (a *Authority) AcknowledgedForSession(
	ctx context.Context,
	key BindingKey,
	instanceID, sessionGeneration string,
) ([]ObservationAck, error) {
	return a.acknowledgedForSession(ctx, key, "", instanceID, sessionGeneration)
}

// AcknowledgedForRuntime returns refresh results only for the authenticated
// runtime identity and its current session.
func (a *Authority) AcknowledgedForRuntime(
	ctx context.Context,
	key BindingKey,
	releaseGroup, instanceID, sessionGeneration string,
) ([]ObservationAck, error) {
	return a.acknowledgedForSession(ctx, key, releaseGroup, instanceID, sessionGeneration)
}

func (a *Authority) acknowledgedForSession(
	ctx context.Context, key BindingKey, releaseGroup, instanceID, sessionGeneration string,
) ([]ObservationAck, error) {
	if err := validateBindingKey(key); err != nil {
		return nil, err
	}
	if a.store == nil {
		return nil, store.ErrNotSupported
	}
	object, err := a.store.Snapshot(ctx, stateKey(key))
	if err != nil {
		return nil, err
	}
	state, err := decodeState(key, object.Payload)
	if err != nil {
		return nil, err
	}
	a.expireObservations(state)
	var acks []ObservationAck
	for _, record := range state.Rounds {
		if record == nil || record.Invalidated || record.Acknowledged == nil {
			continue
		}
		var matched []RefreshRegistration
		for _, reg := range record.Acknowledged.Refreshes {
			refresh := state.Refreshes[refreshRegistrationKey(reg)]
			if reg.ReleaseGroup == releaseGroup && reg.InstanceID == instanceID && reg.SessionGeneration == sessionGeneration &&
				refresh != nil && refresh.Status == refreshAcknowledged && refresh.RoundID == record.Round.RoundID {
				matched = append(matched, reg)
			}
		}
		if len(matched) == 0 {
			continue
		}
		ack := cloneAck(*record.Acknowledged)
		ack.Refreshes = matched
		acks = append(acks, ack)
	}
	slices.SortFunc(acks, func(left, right ObservationAck) int {
		if left.Inventory.Version != right.Inventory.Version {
			if left.Inventory.Version < right.Inventory.Version {
				return -1
			}
			return 1
		}
		return compareString(left.RoundID, right.RoundID)
	})
	return acks, nil
}

// Snapshot performs an authoritative read of one binding partition.
func (a *Authority) Snapshot(ctx context.Context, key BindingKey) (Snapshot, error) {
	if err := validateBindingKey(key); err != nil {
		return Snapshot{}, err
	}
	if a.store == nil {
		return Snapshot{}, store.ErrNotSupported
	}
	object, err := a.store.Snapshot(ctx, stateKey(key))
	if err != nil {
		return Snapshot{}, err
	}
	state, err := decodeState(key, object.Payload)
	if err != nil {
		return Snapshot{}, err
	}
	return snapshotOf(state), nil
}

// HandoffWriter atomically compares the expected writer generation, advances
// it, and invalidates every outstanding refresh association. Data planes must
// register new one-time refresh IDs after handoff.
func (a *Authority) HandoffWriter(
	ctx context.Context,
	key BindingKey,
	request HandoffWriterRequest,
) (WriterLease, error) {
	if request.WriterID == "" {
		return WriterLease{}, fmt.Errorf("discovery: empty writer ID")
	}
	var result WriterLease
	err := a.mutate(ctx, key, func(state *partitionState) error {
		if state.Retired {
			return ErrRetired
		}
		subject := ""
		if grant, ok := adminGrantFrom(ctx); ok {
			subject = grant.Subject
			switch {
			case subject == "", state.Writer.Subject != "" && state.Writer.Subject != subject:
				return ErrWriterForbidden
			case state.Writer.Generation != 0 && state.Writer.Subject == "":
				// Pre-upgrade IDs were client-selected. Only an unscoped
				// credential can re-register the same legacy writer label.
				if !grant.CanAdoptLegacyWriter || request.WriterID != state.Writer.WriterID {
					return ErrWriterForbidden
				}
			}
		} else if state.Writer.Subject != "" {
			return ErrWriterForbidden
		}
		if state.Writer.Generation != request.ExpectedGeneration {
			return store.ErrConflict
		}
		isTakeover := state.Writer.Generation != 0
		state.Writer = WriterLease{
			WriterID:   request.WriterID,
			Subject:    subject,
			Generation: state.Writer.Generation + 1,
		}
		if isTakeover {
			invalidateRefreshAssociations(state)
		}
		result = state.Writer
		return nil
	})
	return result, err
}

// ReplaceInventory publishes a complete current endpoint set. This ordinary
// push updates the view but does not acknowledge or renew any refresh.
func (a *Authority) ReplaceInventory(
	ctx context.Context,
	key BindingKey,
	request ReplaceInventoryRequest,
) (Inventory, error) {
	var result Inventory
	err := a.mutate(ctx, key, func(state *partitionState) error {
		if _, err := authorizeWriter(ctx, state, request.WriterID, request.WriterGeneration); err != nil {
			return err
		}
		if request.Endpoints == nil {
			return fmt.Errorf("discovery: complete inventory endpoints must be non-nil")
		}
		inventory, err := buildInventory(
			request.Version,
			request.WriterGeneration,
			request.Endpoints,
			a.now(),
		)
		if err != nil {
			return err
		}
		switch {
		case request.Version < state.Inventory.Version:
			return ErrStaleInventory
		case request.Version == state.Inventory.Version:
			if state.Inventory.WriterGeneration != request.WriterGeneration ||
				state.Inventory.Digest != inventory.Digest {
				return ErrInventoryMismatch
			}
			result = cloneInventory(state.Inventory)
			return nil
		default:
			state.Inventory = inventory
			result = cloneInventory(inventory)
			return nil
		}
	})
	return result, err
}

// AcquireReference persistently pins a binding. Losing a control connection
// does not release the reference.
func (a *Authority) AcquireReference(ctx context.Context, key BindingKey, reference Reference) error {
	if reference.ID == "" {
		return fmt.Errorf("discovery: empty reference ID")
	}
	if !validReferenceKind(reference.Kind) {
		return fmt.Errorf("discovery: invalid reference kind %q", reference.Kind)
	}
	return a.mutate(ctx, key, func(state *partitionState) error {
		if state.Retired {
			return ErrRetired
		}
		if current, ok := state.References[reference.ID]; ok {
			if current != reference {
				return store.ErrConflict
			}
			return nil
		}
		state.References[reference.ID] = reference
		return nil
	})
}

// ReleaseReference explicitly releases a warm, serving, or in-flight pin.
func (a *Authority) ReleaseReference(ctx context.Context, key BindingKey, referenceID string) error {
	if referenceID == "" {
		return fmt.Errorf("discovery: empty reference ID")
	}
	return a.mutate(ctx, key, func(state *partitionState) error {
		if state.Retired {
			return ErrRetired
		}
		delete(state.References, referenceID)
		return nil
	})
}

// RetireBinding permanently tombstones an unreferenced partition and removes
// its endpoints immediately.
func (a *Authority) RetireBinding(ctx context.Context, key BindingKey) error {
	return a.mutate(ctx, key, func(state *partitionState) error {
		if state.Retired {
			return nil
		}
		if len(state.References) != 0 {
			return ErrBindingInUse
		}
		state.Retired = true
		state.Inventory.Endpoints = []Endpoint{}
		state.Inventory.Digest = inventoryDigest([]Endpoint{})
		state.Inventory.UpdatedAt = a.now()
		invalidateRefreshAssociations(state)
		return nil
	})
}

// RegisterRefresh appends a one-time data-plane refresh to the next unclaimed
// observation round.
func (a *Authority) RegisterRefresh(
	ctx context.Context,
	key BindingKey,
	registration RefreshRegistration,
) error {
	if registration.RefreshID == "" ||
		registration.InstanceID == "" ||
		registration.SessionGeneration == "" {
		return fmt.Errorf("discovery: incomplete refresh registration")
	}
	return a.mutate(ctx, key, func(state *partitionState) error {
		if state.Retired {
			return ErrRetired
		}
		id := refreshRegistrationKey(registration)
		if existing := state.Refreshes[id]; existing != nil {
			if existing.Status == refreshPending || existing.Status == refreshClaimed || existing.Status == refreshAcknowledged {
				return nil
			}
			return fmt.Errorf("discovery: refresh ID already consumed")
		}
		if len(state.Refreshes) >= a.options.MaxPendingRefreshes {
			return ErrQueueFull
		}
		state.Refreshes[id] = &refreshRecord{
			Registration: registration,
			Status:       refreshPending,
			RegisteredAt: a.now(),
		}
		state.Pending = append(state.Pending, id)
		return nil
	})
}

// ClaimObservation freezes up to MaxRefreshBatch pending registrations for
// the current trusted writer. Repeating ClaimID is idempotent and never
// enlarges the frozen scope.
func (a *Authority) ClaimObservation(
	ctx context.Context,
	key BindingKey,
	request ClaimObservationRequest,
) (ObservationRound, error) {
	if request.ClaimID == "" {
		return ObservationRound{}, fmt.Errorf("discovery: empty claim ID")
	}
	var result ObservationRound
	err := a.mutate(ctx, key, func(state *partitionState) error {
		writerID, err := authorizeWriter(ctx, state, request.WriterID, request.WriterGeneration)
		if err != nil {
			return err
		}
		claimKey := observationClaimKey(request.WriterGeneration, request.ClaimID)
		if roundID := state.Claims[claimKey]; roundID != "" {
			record := state.Rounds[roundID]
			if record == nil || record.Invalidated {
				return ErrRoundInvalidated
			}
			if record.WriterID != writerID ||
				record.Round.WriterGeneration != request.WriterGeneration {
				return ErrStaleWriter
			}
			result = cloneRound(record.Round)
			return nil
		}
		if len(state.Pending) == 0 {
			return ErrNoPendingRefresh
		}
		if inFlightRoundCount(state) >= a.options.MaxInFlightRounds {
			return ErrTooManyInFlight
		}
		batchSize := min(len(state.Pending), a.options.MaxRefreshBatch)
		refreshIDs := append([]string(nil), state.Pending[:batchSize]...)
		state.Pending = append([]string(nil), state.Pending[batchSize:]...)
		state.NextRound++
		roundID := "round-" + strconv.FormatUint(state.NextRound, 10)
		round := ObservationRound{
			RoundID:          roundID,
			ClaimID:          request.ClaimID,
			WriterGeneration: request.WriterGeneration,
			Refreshes:        make([]RefreshRegistration, 0, batchSize),
			ClaimedAt:        a.now(),
		}
		for _, refreshID := range refreshIDs {
			refresh := state.Refreshes[refreshID]
			if refresh == nil || refresh.Status != refreshPending {
				return fmt.Errorf("discovery: corrupt pending refresh")
			}
			refresh.Status = refreshClaimed
			refresh.RoundID = roundID
			round.Refreshes = append(round.Refreshes, refresh.Registration)
		}
		state.Rounds[roundID] = &observationRoundRecord{
			Round:    round,
			WriterID: writerID,
		}
		state.Claims[claimKey] = roundID
		result = cloneRound(round)
		return nil
	})
	return result, err
}

// AcknowledgeObservation validates the round and its version/digest against
// the authoritative inventory inside one transaction. A full result can
// atomically replace that inventory; an unchanged result must match exactly.
func (a *Authority) AcknowledgeObservation(
	ctx context.Context,
	key BindingKey,
	result ObservationResult,
) (ObservationAck, error) {
	if result.RoundID == "" {
		return ObservationAck{}, fmt.Errorf("discovery: empty round ID")
	}
	var acknowledgement ObservationAck
	err := a.mutate(ctx, key, func(state *partitionState) error {
		writerID, err := authorizeWriter(ctx, state, result.WriterID, result.WriterGeneration)
		if err != nil {
			return err
		}
		round := state.Rounds[result.RoundID]
		if round == nil {
			return ErrRoundInvalidated
		}
		if round.Invalidated {
			return ErrRoundInvalidated
		}
		if round.WriterID != writerID ||
			round.Round.WriterGeneration != result.WriterGeneration {
			return ErrStaleWriter
		}
		if round.Acknowledged != nil {
			if round.Acknowledged.Inventory.Version != result.InventoryVersion ||
				round.Acknowledged.Inventory.Digest != result.InventoryDigest {
				return ErrInventoryMismatch
			}
			acknowledgement = cloneAck(*round.Acknowledged)
			return nil
		}
		if result.FullInventory {
			if result.Endpoints == nil {
				return fmt.Errorf("discovery: full observation endpoints must be non-nil")
			}
			inventory, err := buildInventory(
				result.InventoryVersion,
				result.WriterGeneration,
				result.Endpoints,
				a.now(),
			)
			if err != nil {
				return err
			}
			if result.InventoryDigest == "" || result.InventoryDigest != inventory.Digest {
				return ErrInventoryMismatch
			}
			if inventory.Version <= state.Inventory.Version {
				return ErrStaleInventory
			}
			state.Inventory = inventory
		} else if state.Inventory.WriterGeneration != result.WriterGeneration ||
			state.Inventory.Version != result.InventoryVersion ||
			state.Inventory.Digest != result.InventoryDigest {
			return ErrInventoryMismatch
		}
		acknowledgement = ObservationAck{
			RoundID:        result.RoundID,
			Refreshes:      append([]RefreshRegistration(nil), round.Round.Refreshes...),
			Inventory:      cloneInventory(state.Inventory),
			AcknowledgedAt: a.now(),
		}
		round.Acknowledged = cloneAckPointer(acknowledgement)
		for _, registration := range round.Round.Refreshes {
			if refresh := state.Refreshes[refreshRegistrationKey(registration)]; refresh != nil {
				refresh.Status = refreshAcknowledged
			}
		}
		return nil
	})
	return acknowledgement, err
}

func (a *Authority) mutate(
	ctx context.Context,
	key BindingKey,
	fn func(*partitionState) error,
) error {
	if err := validateBindingKey(key); err != nil {
		return err
	}
	if a.store == nil {
		return store.ErrNotSupported
	}
	return a.store.Txn(ctx, func(tx store.Txn) error {
		if grant, ok := adminGrantFrom(ctx); ok && grant.Guard != nil {
			if err := grant.Guard(ctx, tx, key); err != nil {
				return err
			}
		}
		object, err := tx.Get(ctx, stateKey(key))
		if err != nil {
			return err
		}
		state, err := decodeState(key, object.Payload)
		if err != nil {
			return err
		}
		if grant, ok := adminGrantFrom(ctx); ok && len(grant.ReleaseGroups) != 0 && grant.scopeRevision != state.ScopeRevision {
			return store.ErrConflict // Publication made the scope proof obsolete; retry authorization.
		}
		a.expireObservations(state)
		if err := fn(state); err != nil {
			return err
		}
		state.StateRevision++
		payload, err := json.Marshal(state)
		if err != nil {
			return fmt.Errorf("discovery: encode partition: %w", err)
		}
		return tx.Put(ctx, store.Object{
			Key:      stateKey(key),
			Revision: strconv.FormatUint(state.StateRevision, 10),
			Payload:  payload,
		}, object.Revision)
	})
}

func (a *Authority) now() time.Time {
	return a.options.Now().UTC().Round(0)
}

// RefreshTTL is the maximum time a refresh can remain routable.
func (a *Authority) RefreshTTL() time.Duration { return a.options.RefreshTTL }

func authorizeWriter(ctx context.Context, state *partitionState, writerID string, generation uint64) (string, error) {
	if state.Retired {
		return "", ErrRetired
	}
	if grant, ok := adminGrantFrom(ctx); ok {
		if grant.Subject == "" || (state.Writer.Subject != "" && grant.Subject != state.Writer.Subject) {
			return "", ErrWriterForbidden
		}
		if state.Writer.Subject == "" {
			return "", ErrStaleWriter // Explicit, authorized handoff is required after upgrade.
		}
		writerID = state.Writer.WriterID
	} else if state.Writer.Subject != "" {
		return "", ErrWriterForbidden
	}
	if writerID == "" ||
		writerID != state.Writer.WriterID ||
		generation == 0 ||
		generation != state.Writer.Generation {
		return "", ErrStaleWriter
	}
	return writerID, nil
}

func invalidateRefreshAssociations(state *partitionState) {
	state.Pending = nil
	for _, refresh := range state.Refreshes {
		if refresh.Status == refreshPending || refresh.Status == refreshClaimed {
			refresh.Status = refreshInvalidated
		}
	}
	for _, round := range state.Rounds {
		if round.Acknowledged == nil {
			round.Invalidated = true
		}
	}
}

func inFlightRoundCount(state *partitionState) int {
	count := 0
	for _, round := range state.Rounds {
		if !round.Invalidated && round.Acknowledged == nil {
			count++
		}
	}
	return count
}

func buildInventory(
	version uint64,
	writerGeneration uint64,
	endpoints []Endpoint,
	updatedAt time.Time,
) (Inventory, error) {
	if version == 0 {
		return Inventory{}, fmt.Errorf("discovery: inventory version must be positive")
	}
	canonical := append([]Endpoint{}, endpoints...)
	for _, endpoint := range canonical {
		if endpoint.ID == "" || endpoint.InstanceGeneration == "" || endpoint.Address == "" {
			return Inventory{}, fmt.Errorf("discovery: incomplete endpoint")
		}
	}
	slices.SortFunc(canonical, compareEndpoints)
	for i := 1; i < len(canonical); i++ {
		if canonical[i-1].ID == canonical[i].ID {
			return Inventory{}, fmt.Errorf("discovery: duplicate endpoint ID %q", canonical[i].ID)
		}
	}
	return Inventory{
		Version:          version,
		Digest:           inventoryDigest(canonical),
		WriterGeneration: writerGeneration,
		Endpoints:        canonical,
		UpdatedAt:        updatedAt,
	}, nil
}

func inventoryDigest(endpoints []Endpoint) string {
	payload, _ := json.Marshal(endpoints)
	sum := sha256.Sum256(payload)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func compareEndpoints(left, right Endpoint) int {
	if left.ID != right.ID {
		return compareString(left.ID, right.ID)
	}
	if left.InstanceGeneration != right.InstanceGeneration {
		return compareString(left.InstanceGeneration, right.InstanceGeneration)
	}
	return compareString(left.Address, right.Address)
}

func compareString(left, right string) int {
	switch {
	case left < right:
		return -1
	case left > right:
		return 1
	default:
		return 0
	}
}

func validReferenceKind(kind ReferenceKind) bool {
	return kind == ReferenceWarmup || kind == ReferenceInService || kind == ReferenceInFlight
}

func validateBindingKey(key BindingKey) error {
	if key.Namespace == "" || key.PoolUID == "" || key.BindingID == "" {
		return fmt.Errorf("discovery: incomplete binding key")
	}
	return nil
}

func stateKey(key BindingKey) store.Key {
	return store.Key{
		Namespace: key.Namespace,
		Kind:      "discovery_partition",
		Name: base64.RawURLEncoding.EncodeToString([]byte(key.PoolUID)) + "." +
			base64.RawURLEncoding.EncodeToString([]byte(key.BindingID)),
	}
}

func newPartitionState(key BindingKey, definition Definition) *partitionState {
	return &partitionState{
		Key:           key,
		Definition:    definition,
		StateRevision: 1,
		Inventory: Inventory{
			Digest:    inventoryDigest([]Endpoint{}),
			Endpoints: []Endpoint{},
		},
		References: make(map[string]Reference),
		Pending:    []string{},
		Refreshes:  make(map[string]*refreshRecord),
		Rounds:     make(map[string]*observationRoundRecord),
		Claims:     make(map[string]string),
	}
}

func decodeState(key BindingKey, payload []byte) (*partitionState, error) {
	state := newPartitionState(key, Definition{})
	if err := json.Unmarshal(payload, state); err != nil {
		return nil, fmt.Errorf("discovery: decode partition: %w", err)
	}
	if state.Key != key {
		return nil, fmt.Errorf("discovery: persisted binding key mismatch")
	}
	if state.References == nil {
		state.References = make(map[string]Reference)
	}
	if state.Pending == nil {
		state.Pending = []string{}
	}
	if state.Refreshes == nil {
		state.Refreshes = make(map[string]*refreshRecord)
	}
	if state.Rounds == nil {
		state.Rounds = make(map[string]*observationRoundRecord)
	}
	if state.Claims == nil {
		state.Claims = make(map[string]string)
	}
	if state.Inventory.Endpoints == nil {
		state.Inventory.Endpoints = []Endpoint{}
	}
	return state, nil
}

func snapshotOf(state *partitionState) Snapshot {
	references := make(map[string]Reference, len(state.References))
	maps.Copy(references, state.References)
	definition := state.Definition
	definition.Selector = maps.Clone(state.Definition.Selector)
	return Snapshot{
		Key:           state.Key,
		Definition:    definition,
		Writer:        state.Writer,
		Inventory:     cloneInventory(state.Inventory),
		References:    references,
		Retired:       state.Retired,
		scopeRevision: state.ScopeRevision,
	}
}

func cloneInventory(inventory Inventory) Inventory {
	inventory.Endpoints = append([]Endpoint{}, inventory.Endpoints...)
	return inventory
}

func cloneRound(round ObservationRound) ObservationRound {
	round.Refreshes = append([]RefreshRegistration(nil), round.Refreshes...)
	return round
}

func cloneAck(ack ObservationAck) ObservationAck {
	ack.Refreshes = append([]RefreshRegistration(nil), ack.Refreshes...)
	ack.Inventory = cloneInventory(ack.Inventory)
	return ack
}

func cloneAckPointer(ack ObservationAck) *ObservationAck {
	cloned := cloneAck(ack)
	return &cloned
}

// TransferWriter fences pending observations and inventory writes in the
// same transaction as the authorized group handoff.
func TransferWriter(ctx context.Context, tx store.Txn, key BindingKey, previous, next string) error {
	obj, err := tx.Get(ctx, stateKey(key))
	if err != nil {
		return err
	}
	state, err := decodeState(key, obj.Payload)
	if err != nil {
		return err
	}
	if state.Writer.Generation == 0 {
		return nil
	}
	if previous == "" || next == "" || state.Writer.Subject != previous || state.Retired || state.Writer.Generation == ^uint64(0) {
		return ErrWriterForbidden
	}
	state.Writer.Subject = next
	state.Writer.Generation++
	invalidateRefreshAssociations(state)
	state.StateRevision++
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return tx.Put(ctx, store.Object{Key: obj.Key, Revision: strconv.FormatUint(state.StateRevision, 10), Payload: data}, obj.Revision)
}
