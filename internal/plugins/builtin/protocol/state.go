package protocol

import (
	"context"
	"fmt"
	"time"
)

// AuthScope is the trusted access scope used to validate opaque state refs.
type AuthScope struct {
	Namespace string
	RouteKey  string
	SubjectID string
	Domain    string // shared state domain when applicable
}

// StateRef is a gateway-managed or opaque upstream state reference.
type StateRef struct {
	OpaqueID   string
	Domain     string
	OwnerID    string
	Generation string
	ExpiresAt  time.Time
	AuthScope  AuthScope
}

// StateDecision is returned by validation/registration helpers.
// UpstreamIntent must be false when validation or registration fails so the
// host never dials or delivers a subsequent-unresolvable reference.
type StateDecision struct {
	OK             bool
	UpstreamIntent bool
	Deliver        bool
	Reason         string
}

// StateStore validates and registers state ownership across DP replicas.
// Implementations are provided by host wiring (I-03); adapters depend on this
// interface only.
type StateStore interface {
	ValidateInput(ctx context.Context, ref StateRef, caller AuthScope) error
	RegisterOutput(ctx context.Context, ref StateRef) error
	Resolve(ctx context.Context, opaqueID string) (StateRef, error)
}

// ValidateInputRef checks an inbound Responses state reference before schedule.
func ValidateInputRef(ctx context.Context, store StateStore, ref StateRef, caller AuthScope) StateDecision {
	if store == nil {
		return StateDecision{Reason: "state_store_unavailable"}
	}
	if ref.OpaqueID == "" {
		return StateDecision{OK: true, UpstreamIntent: true, Deliver: false, Reason: "no_input_state"}
	}
	if err := checkRefIntegrity(ref, caller); err != nil {
		return StateDecision{Reason: err.Error()}
	}
	if err := store.ValidateInput(ctx, ref, caller); err != nil {
		return StateDecision{Reason: err.Error()}
	}
	return StateDecision{OK: true, UpstreamIntent: true, Deliver: false, Reason: "validated"}
}

// RegisterBeforeDelivery registers ownership before the first downstream write
// of a gateway-managed state reference. Failure forbids delivery and send.
func RegisterBeforeDelivery(ctx context.Context, store StateStore, ref StateRef) StateDecision {
	if store == nil {
		return StateDecision{Reason: "state_store_unavailable"}
	}
	if ref.OpaqueID == "" {
		return StateDecision{OK: true, UpstreamIntent: true, Deliver: true, Reason: "no_output_state"}
	}
	if err := store.RegisterOutput(ctx, ref); err != nil {
		return StateDecision{Reason: "registration_failed: " + err.Error()}
	}
	return StateDecision{OK: true, UpstreamIntent: true, Deliver: true, Reason: "registered"}
}

func checkRefIntegrity(ref StateRef, caller AuthScope) error {
	if ref.Domain == "" || ref.OwnerID == "" || ref.Generation == "" {
		return fmt.Errorf("incomplete_state_ref")
	}
	if !ref.ExpiresAt.IsZero() && !time.Now().Before(ref.ExpiresAt) {
		return fmt.Errorf("state_ref_expired")
	}
	if caller.Domain != "" && ref.Domain != caller.Domain {
		return fmt.Errorf("state_domain_mismatch")
	}
	if ref.AuthScope.Namespace != "" && caller.Namespace != "" && ref.AuthScope.Namespace != caller.Namespace {
		return fmt.Errorf("state_namespace_mismatch")
	}
	if ref.AuthScope.SubjectID != "" && caller.SubjectID != "" && ref.AuthScope.SubjectID != caller.SubjectID {
		return fmt.Errorf("state_subject_mismatch")
	}
	if ref.AuthScope.RouteKey != "" && caller.RouteKey != "" && ref.AuthScope.RouteKey != caller.RouteKey {
		return fmt.Errorf("state_route_mismatch")
	}
	return nil
}

// MemoryStateStore is a process-local store for adapter unit/contract tests.
// Production cross-DP resolution is owned by I-03 host wiring.
type MemoryStateStore struct {
	refs            map[string]StateRef
	failValidate    bool
	failRegister    bool
	unavailable     bool
	wrongGeneration string
}

// NewMemoryStateStore creates an empty in-memory state store.
func NewMemoryStateStore() *MemoryStateStore {
	return &MemoryStateStore{refs: make(map[string]StateRef)}
}

// WithValidateFailure forces ValidateInput to fail.
func (s *MemoryStateStore) WithValidateFailure() *MemoryStateStore {
	s.failValidate = true
	return s
}

// WithRegisterFailure forces RegisterOutput to fail.
func (s *MemoryStateStore) WithRegisterFailure() *MemoryStateStore {
	s.failRegister = true
	return s
}

// WithUnavailable marks the store as unusable for resolve paths.
func (s *MemoryStateStore) WithUnavailable() *MemoryStateStore {
	s.unavailable = true
	return s
}

// Put seeds a known reference.
func (s *MemoryStateStore) Put(ref StateRef) {
	if s.refs == nil {
		s.refs = make(map[string]StateRef)
	}
	s.refs[ref.OpaqueID] = ref
}

func (s *MemoryStateStore) ValidateInput(_ context.Context, ref StateRef, caller AuthScope) error {
	if s.unavailable {
		return fmt.Errorf("state_resolve_unavailable")
	}
	if s.failValidate {
		return fmt.Errorf("state_validation_rejected")
	}
	existing, ok := s.refs[ref.OpaqueID]
	if !ok {
		return fmt.Errorf("state_ref_unknown")
	}
	if existing.OwnerID != ref.OwnerID {
		return fmt.Errorf("state_owner_mismatch")
	}
	if existing.Generation != ref.Generation {
		return fmt.Errorf("state_generation_mismatch")
	}
	if s.wrongGeneration != "" && ref.Generation == s.wrongGeneration {
		return fmt.Errorf("state_generation_mismatch")
	}
	return checkRefIntegrity(existing, caller)
}

func (s *MemoryStateStore) RegisterOutput(_ context.Context, ref StateRef) error {
	if s.unavailable {
		return fmt.Errorf("state_resolve_unavailable")
	}
	if s.failRegister {
		return fmt.Errorf("state_registration_rejected")
	}
	if s.refs == nil {
		s.refs = make(map[string]StateRef)
	}
	s.refs[ref.OpaqueID] = ref
	return nil
}

func (s *MemoryStateStore) Resolve(_ context.Context, opaqueID string) (StateRef, error) {
	if s.unavailable {
		return StateRef{}, fmt.Errorf("state_resolve_unavailable")
	}
	ref, ok := s.refs[opaqueID]
	if !ok {
		return StateRef{}, fmt.Errorf("state_ref_unknown")
	}
	return ref, nil
}
