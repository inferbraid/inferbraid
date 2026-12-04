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

	"github.com/inferbraid/inferbraid/sdk/go/store"
)

// Kind identifies an independently revocable immutable object type.
type Kind string

const (
	KindCredential Kind = "credential"
	KindPlugin     Kind = "plugin"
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
}

// Record is an immutable revocation fact.
type Record struct {
	RequestID      string    `json:"requestId"`
	ReleaseGroup   string    `json:"releaseGroup"`
	Kind           Kind      `json:"kind"`
	VersionID      string    `json:"versionId"`
	Watermark      uint64    `json:"watermark"`
	RevokedAt      time.Time `json:"revokedAt"`
	CancelInFlight bool      `json:"cancelInFlight,omitempty"`
	HardDeadline   time.Time `json:"hardDeadline,omitzero"`
}

// Snapshot is the complete authoritative view for one release group.
type Snapshot struct {
	ReleaseGroup string   `json:"releaseGroup"`
	Watermark    uint64   `json:"watermark"`
	Records      []Record `json:"records"`
}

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

// WatermarkAdvancer is the C-02 integration hook for serializing release
// commits against newly persisted revocations.
type WatermarkAdvancer func(context.Context, string, uint64) error

// Authority owns durable revocation facts and authoritative refresh reads.
type Authority struct {
	store store.Store

	mu      sync.RWMutex
	publish Publisher
	advance WatermarkAdvancer
	now     func() time.Time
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

// SetWatermarkAdvancer installs the C-02 coordinator hook.
func (a *Authority) SetWatermarkAdvancer(advance WatermarkAdvancer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.advance = advance
}

// Revoke atomically appends a fact and increments the group watermark.
func (a *Authority) Revoke(ctx context.Context, request Request) (Record, error) {
	if err := validateRequest(request); err != nil {
		return Record{}, err
	}
	if a.store == nil {
		return Record{}, store.ErrNotSupported
	}
	request.HardDeadline = request.HardDeadline.UTC().Round(0)
	var result Record
	var snapshot Snapshot
	err := a.store.Txn(ctx, func(tx store.Txn) error {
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
			return nil
		}
		state.Watermark++
		result = Record{
			RequestID:      request.RequestID,
			ReleaseGroup:   request.ReleaseGroup,
			Kind:           request.Kind,
			VersionID:      request.VersionID,
			Watermark:      state.Watermark,
			RevokedAt:      a.now().UTC(),
			CancelInFlight: request.CancelInFlight,
			HardDeadline:   request.HardDeadline,
		}
		targetKey := targetKey(request.Kind, request.VersionID)
		if prior, exists := state.Records[targetKey]; exists {
			// The target stays revoked. A later request may only strengthen
			// in-flight cancellation, never clear an earlier hard revocation.
			switch {
			case prior.CancelInFlight && result.CancelInFlight:
				result.HardDeadline = earlierHardDeadline(prior.HardDeadline, result.HardDeadline)
			case prior.CancelInFlight:
				result.HardDeadline = prior.HardDeadline
			}
			result.CancelInFlight = prior.CancelInFlight || result.CancelInFlight
		}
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
		return nil
	})
	if err != nil {
		return Record{}, err
	}
	a.mu.RLock()
	publish := a.publish
	advance := a.advance
	a.mu.RUnlock()
	if publish != nil {
		publish(cloneSnapshot(snapshot))
	}
	if advance != nil {
		if err := advance(ctx, request.ReleaseGroup, snapshot.Watermark); err != nil {
			return result, fmt.Errorf("revocations: advance release watermark: %w", err)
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

func requestFingerprint(request Request) string {
	payload, _ := json.Marshal(request)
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
