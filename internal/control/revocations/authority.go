// Package revocations maintains independent, monotonic revocation facts for
// immutable credential and plugin versions.
package revocations

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"sync"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

// Kind identifies an independently revocable immutable object type. The
// concrete type lives in the Store-free sync contract so the data plane never
// imports this control-plane package.
type Kind = syncv1.RevocationKind

const (
	KindCredential = syncv1.RevocationKindCredential
	KindPlugin     = syncv1.RevocationKindPlugin
)

// ErrStaleWatermark prevents rollback, reconnect, or stale refreshes from
// lowering an already observed revocation watermark.
var ErrStaleWatermark = errors.New("revocations: stale watermark")

// Request creates one revocation fact.
type Request struct {
	RequestID      string
	ReleaseGroup   string
	Kind           Kind
	VersionID      string
	CancelInFlight bool
	// HardDeadline is the latest time associated streams may remain active.
	// A zero value means cancellation is immediate when CancelInFlight is true.
	HardDeadline time.Time
	// Reason is optional operator-supplied audit context. It is not part of the
	// revocation identity, so a retry with the same RequestID stays idempotent.
	Reason string `json:"reason,omitempty"`
}

// Record is an immutable revocation fact.
type Record = syncv1.RevocationRecord

// Snapshot is the complete authoritative view for one release group.
type Snapshot = syncv1.RevocationSnapshot

type persistedState struct {
	ReleaseGroup string                  `json:"releaseGroup"`
	Watermark    uint64                  `json:"watermark"`
	Records      map[string]Record       `json:"records"`
	Requests     map[string]requestEntry `json:"requests"`
}

type requestEntry struct {
	Request Request `json:"request"`
	Record  Record  `json:"record"`
}

// Publisher sends an ordinary push after the authoritative transaction commits.
type Publisher func(Snapshot)

// WatermarkAdvancer advances the release commit gate inside the same
// authoritative transaction that persists the revocation fact. Passing a nil
// Txn means the authority has no Store; implementations should fail closed.
type WatermarkAdvancer func(context.Context, store.Txn, string, uint64) error

// WatermarkObserver updates in-process release state after commit. It must
// never lower an already observed watermark.
type WatermarkObserver func(context.Context, string, uint64) error

// AuditWriter persists one audit fact inside the authoritative transaction.
// The actor is the authenticated subject, never a request-body field.
type AuditWriter func(context.Context, store.Txn, Record, string) error

// AuditDetails is the operator-attributed context of one audit fact. Reason is
// bounded free-form text supplied by the authorized caller.
type AuditDetails struct {
	Actor  string
	Reason string
}

// AuditDetailWriter persists one audit fact with its operator context inside
// the authoritative transaction.
type AuditDetailWriter func(context.Context, store.Txn, Record, AuditDetails) error

// Authority owns durable revocation facts and authoritative refresh reads.
type Authority struct {
	store store.Store

	mu          sync.RWMutex
	publish     Publisher
	advance     WatermarkAdvancer
	observe     WatermarkObserver
	auditDetail AuditDetailWriter
	now         func() time.Time
}

// NewAuthority constructs an authority over the generic Store SPI.
func NewAuthority(st store.Store) *Authority {
	return &Authority{store: st, now: time.Now}
}

// SetPublisher installs the best-effort post-commit ordinary-push hook.
func (a *Authority) SetPublisher(publish Publisher) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.publish = publish
}

// SetWatermarkAdvancer installs the release-commit gate hook called inside the
// authoritative transaction. Production wiring should pass the release
// coordinator's AdvanceRevocationWatermarkTx method.
func (a *Authority) SetWatermarkAdvancer(advance WatermarkAdvancer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.advance = advance
}

// SetWatermarkObserver installs the post-commit hook that refreshes cached
// release state. Production wiring should pass the coordinator's
// ObserveRevocationWatermark method.
func (a *Authority) SetWatermarkObserver(observe WatermarkObserver) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.observe = observe
}

// SetAuditor installs the in-transaction audit writer. The legacy writer only
// receives the authenticated actor; callers that need the optional reason use
// SetAuditDetailWriter.
func (a *Authority) SetAuditor(audit AuditWriter) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if audit == nil {
		a.auditDetail = nil
		return
	}
	a.auditDetail = func(ctx context.Context, tx store.Txn, record Record, details AuditDetails) error {
		return audit(ctx, tx, record, details.Actor)
	}
}

// SetAuditDetailWriter installs an in-transaction audit writer that also
// receives the optional operator reason.
func (a *Authority) SetAuditDetailWriter(audit AuditDetailWriter) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.auditDetail = audit
}

// Revoke atomically appends a fact and increments the group watermark.
func (a *Authority) Revoke(ctx context.Context, request Request) (Record, error) {
	return a.RevokeWithActor(ctx, request, "")
}

// RevokeWithActor performs Revoke and attributes the in-transaction audit
// record to the authenticated actor. The actor is not part of the idempotency
// fingerprint, so a retry by the same requestId remains idempotent.
func (a *Authority) RevokeWithActor(ctx context.Context, request Request, actor string) (Record, error) {
	if err := validateRequest(request); err != nil {
		return Record{}, err
	}
	if a.store == nil {
		return Record{}, store.ErrNotSupported
	}
	request.HardDeadline = request.HardDeadline.UTC().Round(0)
	a.mu.RLock()
	publish := a.publish
	advance := a.advance
	observe := a.observe
	audit := a.auditDetail
	a.mu.RUnlock()
	details := AuditDetails{Actor: actor, Reason: request.Reason}

	var result Record
	var snapshot Snapshot
	replay := false
	err := a.store.Txn(ctx, func(tx store.Txn) error {
		replay = false
		key := stateKey(request.ReleaseGroup)
		object, err := tx.Get(ctx, key)
		expected := ""
		state := newState(request.ReleaseGroup)
		switch {
		case err == nil:
			expected = object.Revision
			state, err = decodeState(request.ReleaseGroup, object.Payload)
			if err != nil {
				return err
			}
		case errors.Is(err, store.ErrNotFound):
		default:
			return err
		}
		fingerprint := requestFingerprint(request)
		if existing, ok := state.Requests[request.RequestID]; ok {
			if requestFingerprint(existing.Request) != fingerprint {
				return store.ErrConflict
			}
			result = existing.Record
			snapshot = state.snapshot()
			replay = true
		} else {
			state.Watermark++
			targetKey := targetKey(request.Kind, request.VersionID)
			result = effectiveRecord(request, state.Watermark, a.now().UTC(), state.Records[targetKey])
			state.Records[targetKey] = result
			state.Requests[request.RequestID] = requestEntry{
				Request: request,
				Record:  result,
			}
			payload, err := json.Marshal(state)
			if err != nil {
				return fmt.Errorf("revocations: encode state: %w", err)
			}
			if err := tx.Put(ctx, store.Object{
				Key:      key,
				Revision: strconv.FormatUint(state.Watermark, 10),
				Payload:  payload,
			}, expected); err != nil {
				return err
			}
			snapshot = state.snapshot()
		}
		if audit != nil {
			if err := audit(ctx, tx, result, details); err != nil {
				return fmt.Errorf("revocations: write audit: %w", err)
			}
		}
		// The release commit gate and the revocation fact share this single
		// transaction. A candidate cannot commit against an older watermark
		// after the revocation has become durable.
		if !replay && advance != nil {
			if err := advance(ctx, tx, request.ReleaseGroup, snapshot.Watermark); err != nil {
				return fmt.Errorf("revocations: advance release watermark: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return Record{}, err
	}
	if publish != nil {
		publish(cloneSnapshot(snapshot))
	}
	if observe != nil {
		if err := observe(ctx, request.ReleaseGroup, snapshot.Watermark); err != nil {
			return result, fmt.Errorf("revocations: observe release watermark: %w", err)
		}
	}
	return result, nil
}

// Snapshot performs an authoritative consistent read.
func (a *Authority) Snapshot(ctx context.Context, releaseGroup string) (Snapshot, error) {
	if releaseGroup == "" {
		return Snapshot{}, fmt.Errorf("revocations: empty release group")
	}
	if a.store == nil {
		return Snapshot{}, store.ErrNotSupported
	}
	object, err := a.store.Snapshot(ctx, stateKey(releaseGroup))
	if errors.Is(err, store.ErrNotFound) {
		return Snapshot{ReleaseGroup: releaseGroup, Records: []Record{}}, nil
	}
	if err != nil {
		return Snapshot{}, err
	}
	state, err := decodeState(releaseGroup, object.Payload)
	if err != nil {
		return Snapshot{}, err
	}
	return state.snapshot(), nil
}

// Refresh is the D-03 authoritative-read hook. A caller ahead of this
// authority fails closed instead of renewing from stale state.
func (a *Authority) Refresh(
	ctx context.Context,
	releaseGroup string,
	minimumWatermark uint64,
) (Snapshot, error) {
	snapshot, err := a.Snapshot(ctx, releaseGroup)
	if err != nil {
		return Snapshot{}, err
	}
	if snapshot.Watermark < minimumWatermark {
		return Snapshot{}, ErrStaleWatermark
	}
	return snapshot, nil
}

// IsRevoked implements the credential-delivery revocation boundary using a
// consistent authoritative read.
func (a *Authority) IsRevoked(
	ctx context.Context,
	releaseGroup, kind, versionID string,
) (bool, error) {
	snapshot, err := a.Snapshot(ctx, releaseGroup)
	if err != nil {
		return false, err
	}
	for _, record := range snapshot.Records {
		if string(record.Kind) == kind && record.VersionID == versionID {
			return true, nil
		}
	}
	return false, nil
}

func validateRequest(request Request) error {
	if request.RequestID == "" || request.ReleaseGroup == "" || request.VersionID == "" {
		return fmt.Errorf("revocations: incomplete request")
	}
	if request.Kind != KindCredential && request.Kind != KindPlugin {
		return fmt.Errorf("revocations: unsupported kind")
	}
	if !request.CancelInFlight && !request.HardDeadline.IsZero() {
		return fmt.Errorf("revocations: hard deadline requires in-flight cancellation")
	}
	return nil
}

func newState(group string) *persistedState {
	return &persistedState{
		ReleaseGroup: group,
		Records:      make(map[string]Record),
		Requests:     make(map[string]requestEntry),
	}
}

func decodeState(group string, payload []byte) (*persistedState, error) {
	state := newState(group)
	if err := json.Unmarshal(payload, state); err != nil {
		return nil, fmt.Errorf("revocations: decode group %q: %w", group, err)
	}
	if state.ReleaseGroup != "" && state.ReleaseGroup != group {
		return nil, fmt.Errorf("revocations: persisted group mismatch")
	}
	state.ReleaseGroup = group
	if state.Records == nil {
		state.Records = make(map[string]Record)
	}
	if state.Requests == nil {
		state.Requests = make(map[string]requestEntry)
	}
	return state, nil
}

func (s *persistedState) snapshot() Snapshot {
	result := Snapshot{
		ReleaseGroup: s.ReleaseGroup,
		Watermark:    s.Watermark,
		Records:      make([]Record, 0, len(s.Records)),
	}
	for _, record := range s.Records {
		result.Records = append(result.Records, record)
	}
	sort.Slice(result.Records, func(i, j int) bool {
		if result.Records[i].Watermark != result.Records[j].Watermark {
			return result.Records[i].Watermark < result.Records[j].Watermark
		}
		return targetKey(result.Records[i].Kind, result.Records[i].VersionID) <
			targetKey(result.Records[j].Kind, result.Records[j].VersionID)
	})
	return result
}

func stateKey(group string) store.Key {
	return store.Key{
		Namespace: "_system",
		Kind:      "revocation_state",
		Name:      base64.RawURLEncoding.EncodeToString([]byte(group)),
	}
}

func targetKey(kind Kind, versionID string) string {
	return string(kind) + "\x00" + versionID
}

// requestFingerprint covers only the fields that define the revocation fact.
// Audit context (Reason) and the authenticated actor are deliberately excluded,
// and the field names stay stable for state persisted by earlier versions.
func requestFingerprint(request Request) string {
	payload, _ := json.Marshal(struct {
		RequestID      string
		ReleaseGroup   string
		Kind           Kind
		VersionID      string
		CancelInFlight bool
		HardDeadline   time.Time
	}{
		RequestID:      request.RequestID,
		ReleaseGroup:   request.ReleaseGroup,
		Kind:           request.Kind,
		VersionID:      request.VersionID,
		CancelInFlight: request.CancelInFlight,
		HardDeadline:   request.HardDeadline,
	})
	return string(payload)
}

func earlierHardDeadline(left, right time.Time) time.Time {
	switch {
	case left.IsZero() || right.IsZero():
		return time.Time{}
	case left.Before(right):
		return left
	default:
		return right
	}
}

func cloneSnapshot(input Snapshot) Snapshot {
	input.Records = append([]Record(nil), input.Records...)
	return input
}

func effectiveRecord(request Request, watermark uint64, at time.Time, prior Record) Record {
	result := Record{
		RequestID:      request.RequestID,
		ReleaseGroup:   request.ReleaseGroup,
		Kind:           request.Kind,
		VersionID:      request.VersionID,
		Watermark:      watermark,
		RevokedAt:      at,
		CancelInFlight: request.CancelInFlight,
		HardDeadline:   request.HardDeadline,
	}

	if prior.CancelInFlight {
		// The target stays revoked. A later request may only strengthen
		// in-flight cancellation, never clear an earlier hard revocation.
		if result.CancelInFlight {
			result.HardDeadline = earlierHardDeadline(prior.HardDeadline, result.HardDeadline)
		} else {
			result.HardDeadline = prior.HardDeadline
		}
		result.CancelInFlight = true
	}
	return result
}
