package withdrawal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/inferbraid/inferbraid/internal/control/expiry"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

const (
	storeNamespace = "inferbraid-system"
	storeKind      = "withdrawal"
	indexKind      = "withdrawal_index"
)

// Service is the durable withdrawal authority used by Admin and sync.
type Service struct {
	backend    store.Store
	dispatcher Dispatcher
	gate       GateClearer
	clock      func() time.Time

	mu sync.Mutex
}

// New constructs a Store-backed withdrawal service.
func New(backend store.Store) *Service {
	return &Service{
		backend: backend,
		clock:   func() time.Time { return time.Now().UTC() },
	}
}

// SetDispatcher registers the sync Drain issuer.
func (s *Service) SetDispatcher(d Dispatcher) { s.dispatcher = d }

// SetGateClearer registers release-gate side effects.
func (s *Service) SetGateClearer(g GateClearer) { s.gate = g }

// SetClock replaces the wall clock (tests).
func (s *Service) SetClock(clock func() time.Time) {
	if clock != nil {
		s.clock = clock
	}
}

// Create persists a new withdrawal or returns the existing identical record.
func (s *Service) Create(ctx context.Context, req CreateRequest) (Operation, error) {
	if err := validateCreate(req); err != nil {
		return Operation{}, err
	}
	now := s.clock()
	req.IngressCoverage = normalizeCoverage(req.IngressCoverage)
	var created Operation
	err := s.mutateWithTx(ctx, req.ID, func(tx store.Txn) error {
		return ensureSingleActiveTx(ctx, tx, req)
	}, func(existing *Operation, _ string) (Operation, string, error) {
		if existing != nil {
			if sameCreate(*existing, req) {
				created = *existing
				return *existing, "", nil
			}
			return Operation{}, "", fmt.Errorf("%w: operation %q parameters differ", ErrConflict, req.ID)
		}
		op := Operation{
			ID:                  req.ID,
			ReleaseGroup:        req.ReleaseGroup,
			InstanceID:          req.InstanceID,
			AdmissionGeneration: req.AdmissionGeneration,
			SessionGeneration:   req.SessionGeneration,
			IngressCoverage:     append([]string(nil), req.IngressCoverage...),
			CoverageVersion:     req.CoverageVersion,
			State:               StatePending,
			CreatedAt:           now,
			UpdatedAt:           now,
			ExpiresAt:           req.ExpiresAt.UTC(),
			Events: []Event{{
				At: now, Type: "created", Actor: "deployer",
				Detail: "withdrawal recorded",
			}},
		}
		created = op
		return op, "1", nil
	})
	if err != nil {
		return Operation{}, err
	}
	return created, nil
}

// Get returns one durable operation.
func (s *Service) Get(ctx context.Context, id string) (Operation, error) {
	if id == "" {
		return Operation{}, fmt.Errorf("%w: empty id", ErrInvalid)
	}
	obj, err := s.backend.Snapshot(ctx, keyFor(id))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return Operation{}, ErrNotFound
		}
		return Operation{}, err
	}
	var op Operation
	if err := json.Unmarshal(obj.Payload, &op); err != nil {
		return Operation{}, fmt.Errorf("withdrawal: decode %q: %w", id, err)
	}
	return op, nil
}

// PendingDrain reads a confirmed handoff until the same admission is drained.
// The transport fills in the current authoritative session generation.
func (s *Service) PendingDrain(ctx context.Context, group, instance, admission string) (*DrainCommand, error) {
	if s == nil || s.backend == nil || admission == "" {
		return nil, nil
	}
	return pendingDrain(ctx, s.backend.Snapshot, group, instance, admission)
}

// BlocksAdmission checks for a confirmed drain inside an admission transaction.
func (s *Service) BlocksAdmission(ctx context.Context, tx store.Txn, group, instance, admission string) (bool, error) {
	if s == nil || tx == nil || admission == "" {
		return false, nil
	}
	command, err := pendingDrain(ctx, tx.Get, group, instance, admission)
	return command != nil, err
}

func pendingDrain(ctx context.Context, read func(context.Context, store.Key) (store.Object, error), group, instance, admission string) (*DrainCommand, error) {
	obj, err := read(ctx, indexKey(group, admission))
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var index admissionIndex
	if err := json.Unmarshal(obj.Payload, &index); err != nil {
		return nil, fmt.Errorf("withdrawal: decode admission index: %w", err)
	}
	if index.InstanceID != instance || index.ActiveID == "" {
		return nil, nil
	}
	obj, err = read(ctx, keyFor(index.ActiveID))
	if err != nil {
		return nil, err
	}
	var op Operation
	if err := json.Unmarshal(obj.Payload, &op); err != nil {
		return nil, fmt.Errorf("withdrawal: decode %q: %w", index.ActiveID, err)
	}
	if !op.pendingDrain() || op.ReleaseGroup != group ||
		op.InstanceID != instance || op.AdmissionGeneration != admission {
		return nil, nil
	}
	return &DrainCommand{
		WithdrawalID: op.ID, InstanceID: instance, ReleaseGroup: group,
		AdmissionGeneration: admission,
	}, nil
}

func (o Operation) pendingDrain() bool {
	return o.IngressConfirmed && o.Evidence == EvidenceHandoff &&
		len(o.IngressCoverage) != 0 && !o.TerminationConfirmed &&
		(o.State == StateDrainIssued || o.State == StateDraining)
}

// ConfirmIngress records handoff or isolated evidence. Missing coverage pauses
// replacement; only handoff may trigger Drain.
func (s *Service) ConfirmIngress(ctx context.Context, id string, conf IngressConfirmation) (Operation, error) {
	if id == "" {
		return Operation{}, fmt.Errorf("%w: empty id", ErrInvalid)
	}
	evidence := strings.TrimSpace(conf.Evidence)
	if evidence != EvidenceHandoff && evidence != EvidenceIsolated {
		return Operation{}, fmt.Errorf("%w: evidence must be handoff or isolated", ErrInvalid)
	}
	now := conf.ConfirmedAt
	if now.IsZero() {
		now = s.clock()
	} else {
		now = now.UTC()
	}
	var out Operation
	var drainCmd *DrainCommand
	err := s.mutate(ctx, id, func(existing *Operation, rev string) (Operation, string, error) {
		if existing == nil {
			return Operation{}, "", ErrNotFound
		}
		op := *existing
		if !op.ExpiresAt.IsZero() && now.After(op.ExpiresAt) {
			op.State = StateExpired
			op.UpdatedAt = now
			op.Events = append(op.Events, Event{At: now, Type: "expired", Detail: "confirmation after expiry"})
			out = op
			return op, nextRev(rev), nil
		}
		if conf.CoverageVersion != "" && conf.CoverageVersion != op.CoverageVersion {
			return Operation{}, "", fmt.Errorf("%w: coverage version mismatch", ErrConflict)
		}
		if conf.IncompleteCoverage || len(op.IngressCoverage) == 0 {
			op.State = StatePaused
			op.PausedReason = "incomplete_ingress_coverage"
			op.UpdatedAt = now
			op.Events = append(op.Events, Event{
				At: now, Type: "paused", Actor: "ingress",
				Detail: "coverage incomplete; replacement paused",
			})
			out = op
			return op, nextRev(rev), nil
		}
		if op.IngressConfirmed && op.Evidence == evidence {
			out = op
			return op, "", nil
		}
		if op.IngressConfirmed && op.Evidence != evidence {
			return Operation{}, "", fmt.Errorf("%w: evidence already recorded as %s", ErrConflict, op.Evidence)
		}
		op.IngressConfirmed = true
		op.Evidence = evidence
		op.UpdatedAt = now
		switch evidence {
		case EvidenceHandoff:
			op.State = StateIngressHandoff
			op.Events = append(op.Events, Event{
				At: now, Type: "ingress_handoff", Actor: "ingress",
				Detail: "allocation barrier confirmed",
			})
			drainCmd = &DrainCommand{
				WithdrawalID:        op.ID,
				InstanceID:          op.InstanceID,
				AdmissionGeneration: op.AdmissionGeneration,
				SessionGeneration:   op.SessionGeneration,
				ReleaseGroup:        op.ReleaseGroup,
			}
			op.State = StateDrainIssued
			op.Events = append(op.Events, Event{
				At: now, Type: "drain_issued", Actor: "control-plane",
			})
		case EvidenceIsolated:
			op.State = StateIngressIsolated
			op.ClearsUnknownBlock = true
			op.LosslessComplete = false
			op.Events = append(op.Events, Event{
				At: now, Type: "ingress_isolated", Actor: "ingress",
				Detail: "isolation clears lost-session block only",
			})
		}
		out = op
		return op, nextRev(rev), nil
	})
	if err != nil {
		return Operation{}, err
	}
	if drainCmd != nil && s.dispatcher != nil {
		if err := s.dispatcher.IssueDrain(*drainCmd); err != nil {
			return out, fmt.Errorf("withdrawal: issue drain: %w", err)
		}
	}
	if out.ClearsUnknownBlock && out.Evidence == EvidenceIsolated && s.gate != nil {
		_ = s.gate.ClearUnknownBlock(out.ReleaseGroup, out.InstanceID, out.AdmissionGeneration)
	}
	return out, nil
}

// ConfirmTermination records a trusted platform termination proof. It clears
// the Unknown block and is never counted as lossless handoff.
func (s *Service) ConfirmTermination(ctx context.Context, id string, conf TerminationConfirmation) (Operation, error) {
	if id == "" {
		return Operation{}, fmt.Errorf("%w: empty id", ErrInvalid)
	}
	now := conf.ConfirmedAt
	if now.IsZero() {
		now = s.clock()
	} else {
		now = now.UTC()
	}
	var out Operation
	err := s.mutate(ctx, id, func(existing *Operation, rev string) (Operation, string, error) {
		if existing == nil {
			return Operation{}, "", ErrNotFound
		}
		op := *existing
		if op.TerminationConfirmed {
			out = op
			return op, "", nil
		}
		op.TerminationConfirmed = true
		op.ClearsUnknownBlock = true
		op.LosslessComplete = false
		op.Evidence = EvidenceTerminated
		op.State = StateTerminated
		op.UpdatedAt = now
		op.Events = append(op.Events, Event{
			At: now, Type: "termination_confirmed", Actor: "platform",
			Detail: "trusted terminate proof; not lossless",
		})
		out = op
		return op, nextRev(rev), nil
	})
	if err != nil {
		return Operation{}, err
	}
	if s.gate != nil {
		_ = s.gate.ClearUnknownBlock(out.ReleaseGroup, out.InstanceID, out.AdmissionGeneration)
	}
	return out, nil
}

// RecordDrainReport applies Draining / InstanceDrained reports from the DP.
func (s *Service) RecordDrainReport(ctx context.Context, report DrainReport) (Operation, error) {
	if report.WithdrawalID == "" {
		return Operation{}, fmt.Errorf("%w: empty withdrawal id", ErrInvalid)
	}
	now := report.ReportedAt
	if now.IsZero() {
		now = s.clock()
	} else {
		now = now.UTC()
	}
	var out Operation
	err := s.mutate(ctx, report.WithdrawalID, func(existing *Operation, rev string) (Operation, string, error) {
		if existing == nil {
			return Operation{}, "", ErrNotFound
		}
		op := *existing
		if report.InstanceID != "" && report.InstanceID != op.InstanceID {
			return Operation{}, "", fmt.Errorf("%w: instance mismatch", ErrConflict)
		}
		if report.SessionGeneration != "" &&
			op.SessionGeneration != "" &&
			report.SessionGeneration != op.SessionGeneration {
			return Operation{}, "", fmt.Errorf("%w: stale session", ErrConflict)
		}
		if report.AdmissionGeneration != "" &&
			report.AdmissionGeneration != op.AdmissionGeneration {
			return Operation{}, "", fmt.Errorf("%w: stale admission", ErrConflict)
		}
		if !advanceDrain(&op, report, now) {
			out = op
			return op, "", nil
		}
		out = op
		return op, nextRev(rev), nil
	})
	if err != nil {
		return Operation{}, err
	}
	if out.DataPlaneDraining && s.gate != nil {
		_ = s.gate.MarkMemberDraining(out.ReleaseGroup, out.InstanceID, out.SessionGeneration)
	}
	if out.InstanceDrained && s.gate != nil {
		_ = s.gate.RemoveDrainedMember(out.ReleaseGroup, out.InstanceID)
	}
	return out, nil
}

// RecordCurrentDrainReport updates a handoff in the same transaction that
// validates the current release member and changes its gate membership.
func (s *Service) RecordCurrentDrainReport(ctx context.Context, tx store.Txn, group, admission string, report DrainReport) (bool, error) {
	obj, err := tx.Get(ctx, keyFor(report.WithdrawalID))
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var op Operation
	if err := json.Unmarshal(obj.Payload, &op); err != nil {
		return false, fmt.Errorf("withdrawal: decode drain report operation: %w", err)
	}
	if !op.pendingDrain() || op.ReleaseGroup != group ||
		op.InstanceID != report.InstanceID || op.AdmissionGeneration != admission {
		return false, nil
	}
	if !advanceDrain(&op, report, s.clock()) {
		return false, nil
	}
	payload, err := json.Marshal(op)
	if err != nil {
		return false, err
	}
	if err := tx.Put(ctx, store.Object{
		Key: obj.Key, Revision: nextRev(obj.Revision), Payload: payload,
	}, obj.Revision); err != nil {
		return false, err
	}
	return true, s.putIndex(ctx, tx, op)
}

func advanceDrain(op *Operation, report DrainReport, now time.Time) bool {
	changed := false
	if report.Draining && !op.DataPlaneDraining {
		op.DataPlaneDraining = true
		if !op.InstanceDrained {
			op.State = StateDraining
		}
		op.Events = append(op.Events, Event{At: now, Type: "draining", Actor: "data-plane"})
		changed = true
	}
	if report.ForceCancelCount > op.ForceCancelCount {
		op.ForceCancelCount = report.ForceCancelCount
		op.LosslessComplete = false
		changed = true
	}
	if report.InstanceDrained && !op.InstanceDrained {
		op.InstanceDrained = true
		op.State = StateInstanceDrained
		op.LosslessComplete = op.Evidence == EvidenceHandoff && op.ForceCancelCount == 0
		op.Events = append(op.Events, Event{
			At: now, Type: "instance_drained", Actor: "data-plane",
			Detail: fmt.Sprintf("lossless=%v forceCancel=%d", op.LosslessComplete, op.ForceCancelCount),
		})
		changed = true
	}
	if changed {
		op.UpdatedAt = now
	}
	return changed
}

// Expire marks overdue pending operations while retaining auditable state.
func (s *Service) Expire(ctx context.Context, id string, now time.Time) (Operation, error) {
	if now.IsZero() {
		now = s.clock()
	} else {
		now = now.UTC()
	}
	var out Operation
	err := s.mutate(ctx, id, func(existing *Operation, rev string) (Operation, string, error) {
		if existing == nil {
			return Operation{}, "", ErrNotFound
		}
		op := *existing
		if op.ExpiresAt.IsZero() || !now.After(op.ExpiresAt) {
			out = op
			return op, "", nil
		}
		// Another CP may have expired the same operation since List.
		if op.InstanceDrained || op.TerminationConfirmed || op.State == StateExpired || op.State == StateTerminated {
			out = op
			return op, "", nil
		}
		op.State = StateExpired
		op.UpdatedAt = now
		op.Events = append(op.Events, Event{At: now, Type: "expired", Detail: "operation deadline exceeded"})
		out = op
		return op, nextRev(rev), nil
	})
	return out, err
}

// ExpireAll advances every overdue operation from authoritative Store state.
// It does not infer isolation or drain from expiration and writes at most one
// terminal transition per operation.
func (s *Service) ExpireAll(ctx context.Context, now time.Time) ([]Operation, error) {
	lister, ok := s.backend.(store.Lister)
	if !ok {
		return nil, store.ErrNotSupported
	}
	objects, err := lister.List(ctx, store.ListFilter{Namespace: storeNamespace, Kind: storeKind})
	if err != nil {
		return nil, err
	}
	expired := make([]Operation, 0)
	for _, object := range objects {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var op Operation
		if err := json.Unmarshal(object.Payload, &op); err != nil {
			return nil, fmt.Errorf("withdrawal: decode %q: %w", object.Key.Name, err)
		}
		if op.ExpiresAt.IsZero() || !now.After(op.ExpiresAt) ||
			op.InstanceDrained || op.TerminationConfirmed || op.State == StateExpired || op.State == StateTerminated {
			continue
		}
		updated, err := s.Expire(ctx, op.ID, now)
		if err != nil {
			return nil, err
		}
		expired = append(expired, updated)
	}
	return expired, nil
}

// RunExpiryLoop retries failed scans until cancellation, independently of DP reports.
func (s *Service) RunExpiryLoop(ctx context.Context, interval time.Duration) error {
	return expiry.Run(ctx, "withdrawal", interval, func(ctx context.Context, now time.Time) error {
		_, err := s.ExpireAll(ctx, now)
		return err
	})
}

// MayReplace reports whether replacement may continue for this operation.
func (s *Service) MayReplace(op Operation) error {
	switch op.State {
	case StatePaused:
		return fmt.Errorf("%w: %s", ErrPaused, op.PausedReason)
	case StateExpired:
		return fmt.Errorf("%w: operation expired", ErrConflict)
	default:
		return nil
	}
}

func (s *Service) mutate(
	ctx context.Context,
	id string,
	fn func(existing *Operation, revision string) (Operation, string, error),
) error {
	return s.mutateWithTx(ctx, id, nil, fn)
}

func (s *Service) mutateWithTx(
	ctx context.Context,
	id string,
	before func(tx store.Txn) error,
	fn func(existing *Operation, revision string) (Operation, string, error),
) error {
	if s == nil || s.backend == nil {
		return store.ErrNotSupported
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.backend.Txn(ctx, func(tx store.Txn) error {
		if before != nil {
			if err := before(tx); err != nil {
				return err
			}
		}
		obj, err := tx.Get(ctx, keyFor(id))
		var existing *Operation
		revision := ""
		switch {
		case errors.Is(err, store.ErrNotFound):
			existing = nil
		case err != nil:
			return err
		default:
			var op Operation
			if err := json.Unmarshal(obj.Payload, &op); err != nil {
				return fmt.Errorf("withdrawal: decode: %w", err)
			}
			existing = &op
			revision = obj.Revision
		}
		next, writeRev, err := fn(existing, revision)
		if err != nil {
			return err
		}
		if writeRev == "" {
			return nil
		}
		payload, err := json.Marshal(next)
		if err != nil {
			return err
		}
		if err := tx.Put(ctx, store.Object{
			Key: keyFor(id), Revision: writeRev, Payload: payload,
		}, revision); err != nil {
			return err
		}
		return s.putIndex(ctx, tx, next)
	})
}

func (s *Service) putIndex(ctx context.Context, tx store.Txn, op Operation) error {
	key := indexKey(op.ReleaseGroup, op.AdmissionGeneration)
	obj, err := tx.Get(ctx, key)
	revision := ""
	var index admissionIndex
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		return err
	default:
		revision = obj.Revision
		_ = json.Unmarshal(obj.Payload, &index)
	}
	index.ActiveID = op.ID
	index.InstanceID = op.InstanceID
	index.State = op.State
	payload, err := json.Marshal(index)
	if err != nil {
		return err
	}
	return tx.Put(ctx, store.Object{
		Key: key, Revision: nextRev(revision), Payload: payload,
	}, revision)
}

func ensureSingleActiveTx(ctx context.Context, tx store.Txn, req CreateRequest) error {
	obj, err := tx.Get(ctx, indexKey(req.ReleaseGroup, req.AdmissionGeneration))
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var index admissionIndex
	if err := json.Unmarshal(obj.Payload, &index); err != nil {
		return err
	}
	if index.ActiveID == "" || index.ActiveID == req.ID {
		return nil
	}
	active, err := tx.Get(ctx, keyFor(index.ActiveID))
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var existing Operation
	if err := json.Unmarshal(active.Payload, &existing); err != nil {
		return err
	}
	if existing.InstanceDrained || existing.TerminationConfirmed ||
		existing.State == StateExpired || existing.State == StateTerminated {
		return nil
	}
	return fmt.Errorf("%w: admission generation %q already has active withdrawal %q",
		ErrConflict, req.AdmissionGeneration, index.ActiveID)
}

type admissionIndex struct {
	ActiveID   string `json:"activeId"`
	InstanceID string `json:"instanceId"`
	State      string `json:"state"`
}

func validateCreate(req CreateRequest) error {
	switch {
	case req.ID == "":
		return fmt.Errorf("%w: id required", ErrInvalid)
	case req.ReleaseGroup == "":
		return fmt.Errorf("%w: releaseGroup required", ErrInvalid)
	case req.InstanceID == "":
		return fmt.Errorf("%w: instanceId required", ErrInvalid)
	case req.AdmissionGeneration == "":
		return fmt.Errorf("%w: admissionGeneration required", ErrInvalid)
	case req.CoverageVersion == "":
		return fmt.Errorf("%w: coverageVersion required", ErrInvalid)
	default:
		return nil
	}
}

func sameCreate(op Operation, req CreateRequest) bool {
	return op.ReleaseGroup == req.ReleaseGroup &&
		op.InstanceID == req.InstanceID &&
		op.AdmissionGeneration == req.AdmissionGeneration &&
		op.SessionGeneration == req.SessionGeneration &&
		op.CoverageVersion == req.CoverageVersion &&
		slices.Equal(op.IngressCoverage, normalizeCoverage(req.IngressCoverage))
}

func normalizeCoverage(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]struct{}{}
	for _, item := range in {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if _, ok := seen[item]; ok {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	slices.Sort(out)
	return out
}

func keyFor(id string) store.Key {
	return store.Key{Namespace: storeNamespace, Kind: storeKind, Name: id}
}

func indexKey(group, admission string) store.Key {
	return store.Key{
		Namespace: storeNamespace,
		Kind:      indexKind,
		Name:      group + "/" + admission,
	}
}

func nextRev(current string) string {
	if current == "" {
		return "1"
	}
	var n int
	if _, err := fmt.Sscanf(current, "%d", &n); err == nil {
		return fmt.Sprintf("%d", n+1)
	}
	return current + ".1"
}
