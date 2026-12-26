package revocations

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/inferbraid/inferbraid/sdk/go/store"
)

// RecoveryPoint must come from an independent, trusted checkpoint. Generation
// identifies the frozen recovery run, not a DP admission or session generation.
type RecoveryPoint struct {
	ReleaseGroup string
	Generation   string
	Watermark    uint64
}

// OfflineLedger is an opaque copy of a frozen authority's complete history.
// It carries no authentication or permission to admit traffic.
type OfflineLedger struct {
	point  RecoveryPoint
	object store.Object
	state  persistedState
	audits []store.Object
}

// ReadOfflineLedger requires a trusted, quiescent source with Admin auditing
// and the release gate enabled. Never derive the checkpoint from a stale copy.
func ReadOfflineLedger(ctx context.Context, source store.Store, point RecoveryPoint) (*OfflineLedger, error) {
	if source == nil || point.ReleaseGroup == "" || point.Generation == "" || point.Watermark == 0 {
		return nil, errors.New("revocations: incomplete recovery checkpoint")
	}
	var ledger *OfflineLedger
	err := source.Txn(ctx, func(tx store.Txn) error {
		var err error
		ledger, err = readLedger(ctx, tx, point.ReleaseGroup)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("revocations: read frozen authority: %w", err)
	}
	if ledger.state.Watermark != point.Watermark {
		return nil, ErrStaleWatermark
	}
	ledger.point = point
	return ledger, nil
}

// RestoreOffline applies a verified extension to a stopped, isolated Store.
// Use the target coordinator's AdvanceRevocationWatermarkTx. Discard all
// in-memory coordinators after recovery. No publish, renewal or admission occurs.
func (l *OfflineLedger) RestoreOffline(ctx context.Context, target store.Store, expected RecoveryPoint, advance WatermarkAdvancer) error {
	if l == nil || l.point != expected || expected.Watermark == 0 || target == nil || advance == nil {
		return errors.New("revocations: missing or mismatched recovery evidence")
	}
	return target.Txn(ctx, func(tx store.Txn) error {
		prior, err := readLedger(ctx, tx, expected.ReleaseGroup)
		if err != nil {
			return fmt.Errorf("revocations: verify backup prefix: %w", err)
		}
		if prior.state.Watermark > expected.Watermark {
			return ErrStaleWatermark
		}
		for id, entry := range prior.state.Requests {
			if l.state.Requests[id] != entry {
				return store.ErrConflict
			}
		}
		for i, audit := range prior.audits {
			if !bytes.Equal(audit.Payload, l.audits[i].Payload) {
				return store.ErrConflict
			}
		}
		if prior.state.Watermark == expected.Watermark {
			return nil
		}
		if err := tx.Put(ctx, l.object, prior.object.Revision); err != nil {
			return fmt.Errorf("revocations: restore ledger: %w", err)
		}
		for _, audit := range l.audits[len(prior.audits):] {
			if err := tx.Put(ctx, audit, ""); err != nil {
				return fmt.Errorf("revocations: restore immutable audit: %w", err)
			}
		}
		if err := advance(ctx, tx, expected.ReleaseGroup, expected.Watermark); err != nil {
			return fmt.Errorf("revocations: advance recovery gate: %w", err)
		}
		return verifyGate(ctx, tx, expected.ReleaseGroup, expected.Watermark)
	})
}

func verifyGate(ctx context.Context, tx store.Txn, group string, watermark uint64) error {
	obj, err := tx.Get(ctx, store.Key{Namespace: "_system", Kind: "release_group_state", Name: group})
	if err != nil {
		return fmt.Errorf("revocations: read release gate: %w", err)
	}
	var gate struct {
		ReleaseGroup        string
		RevocationWatermark uint64
		StateRevision       uint64
	}
	if err := json.Unmarshal(obj.Payload, &gate); err != nil {
		return fmt.Errorf("revocations: decode release gate: %w", err)
	}
	if gate.ReleaseGroup != group || gate.RevocationWatermark != watermark ||
		gate.StateRevision == 0 || obj.Revision != strconv.FormatUint(gate.StateRevision, 10) {
		return store.ErrConflict
	}
	return nil
}

func readLedger(ctx context.Context, tx store.Txn, group string) (*OfflineLedger, error) {
	obj, err := tx.Get(ctx, stateKey(group))
	if err != nil {
		return nil, fmt.Errorf("revocations: read ledger: %w", err)
	}
	l := &OfflineLedger{object: obj}
	s := &l.state
	if err := json.Unmarshal(obj.Payload, s); err != nil {
		return nil, fmt.Errorf("revocations: decode ledger: %w", err)
	}
	// Only accept the current writer's complete encoding. Unknown fields,
	// duplicate keys and omitted zero-valued command fields are ambiguous.
	canonical, err := json.Marshal(s)
	if err != nil {
		return nil, fmt.Errorf("revocations: encode recovery state: %w", err)
	}
	if !bytes.Equal(canonical, obj.Payload) || s.ReleaseGroup != group || s.Watermark == 0 ||
		s.Watermark != uint64(len(s.Requests)) || obj.Revision != strconv.FormatUint(s.Watermark, 10) {
		return nil, store.ErrConflict
	}
	if err := verifyGate(ctx, tx, group, s.Watermark); err != nil {
		return nil, err
	}
	ordered := make([]requestEntry, len(s.Requests))
	for id, e := range s.Requests {
		w := e.Record.Watermark
		if id != e.Request.RequestID || e.Request.ReleaseGroup != group || validateRequest(e.Request) != nil ||
			e.Record.RevokedAt.IsZero() || w == 0 || w > s.Watermark || ordered[w-1].Record.Watermark != 0 {
			return nil, store.ErrConflict
		}
		ordered[w-1] = e
	}
	latest := make(map[string]Record)
	for _, e := range ordered {
		r := e.Request
		key := targetKey(r.Kind, r.VersionID)
		want := effectiveRecord(r, e.Record.Watermark, e.Record.RevokedAt, latest[key])
		if e.Record != want {
			return nil, store.ErrConflict
		}
		latest[key] = want
		audit, err := readAudit(ctx, tx, e)
		if err != nil {
			return nil, err
		}
		l.audits = append(l.audits, audit)
	}
	if len(latest) != len(s.Records) {
		return nil, store.ErrConflict
	}
	for key, r := range latest {
		if s.Records[key] != r {
			return nil, store.ErrConflict
		}
	}
	return l, nil
}

// Read the immutable Admin audit verbatim. Re-running the writer would lose
// the authenticated actor and replace the original recording time.
func readAudit(ctx context.Context, tx store.Txn, e requestEntry) (store.Object, error) {
	r := e.Record
	encode := base64.RawURLEncoding.EncodeToString
	key := store.Key{Namespace: "_system", Kind: "revocation_audit", Name: encode([]byte(r.ReleaseGroup)) + "." + encode([]byte(r.RequestID))}
	obj, err := tx.Get(ctx, key)
	if err != nil {
		return store.Object{}, fmt.Errorf("revocations: read original audit: %w", err)
	}
	var a struct {
		RequestID, ReleaseGroup, VersionID, Actor, Reason string
		Kind                                              Kind
		Watermark                                         uint64
		CancelInFlight                                    bool
		RevokedAt, RecordedAt                             time.Time
	}
	if err := json.Unmarshal(obj.Payload, &a); err != nil {
		return store.Object{}, fmt.Errorf("revocations: decode original audit: %w", err)
	}
	if obj.Revision != "1" || a.RequestID != r.RequestID || a.ReleaseGroup != r.ReleaseGroup ||
		a.VersionID != r.VersionID || a.Kind != r.Kind || a.Watermark != r.Watermark || a.CancelInFlight != r.CancelInFlight ||
		a.RevokedAt != r.RevokedAt || a.RecordedAt.IsZero() || a.Actor == "" || a.Reason != e.Request.Reason {
		return store.Object{}, store.ErrConflict
	}
	return obj, nil
}
