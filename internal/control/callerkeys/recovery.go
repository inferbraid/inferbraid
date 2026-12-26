package callerkeys

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/inferbraid/inferbraid/sdk/go/store"
)

// RecoveryPoint binds a frozen, Store-wide CallerKey state, including disabled
// rows. Protect it independently of the backup. It is neither authenticated
// by this package nor an admission grant.
type RecoveryPoint struct {
	Generation uint64
	Digest     [sha256.Size]byte
}

var errEvidence = errors.New("callerkeys: missing, invalid or divergent recovery evidence")

// Only the last operation is attested. Do not persist deleted key material.
type receipt struct {
	DeleteV1 string `json:"deleteV1"`
}

func deletionReceipt(previous, removed store.Object) []byte {
	sum := objectDigest([]store.Object{previous, removed})
	raw, _ := json.Marshal(receipt{DeleteV1: hex.EncodeToString(sum[:])})
	return raw
}

// Use a fixed encoding of string fields and opaque byte slices. The digest
// never depends on driver ordering or on a filtered hot-sync projection.
func objectDigest(objects []store.Object) [sha256.Size]byte {
	h := sha256.New()
	enc := json.NewEncoder(h)
	for _, o := range objects {
		_ = enc.Encode(o)
	}
	var sum [sha256.Size]byte
	copy(sum[:], h.Sum(nil))
	return sum
}

type recoveryState struct {
	legacyDelete bool
	point        RecoveryPoint
	marker       store.Object
	rows         map[store.Key]store.Object
}

// ReadRecoveryPoint reads a trusted, write-frozen authority. Keep the result
// outside the recovery copy and require it again when restoring.
func ReadRecoveryPoint(ctx context.Context, source store.Store) (RecoveryPoint, error) {
	state, err := readFrozen(ctx, source, readState)
	if err != nil {
		return RecoveryPoint{}, err
	}
	return state.point, nil
}

// ReadExactPoint fingerprints a frozen Store for an independent, exact
// cold-start comparison. A legacy deletion has no replay evidence.
func ReadExactPoint(ctx context.Context, source store.Store) (RecoveryPoint, error) {
	state, err := readFrozen(ctx, source, readExactState)
	return state.point, err
}

func readFrozen(ctx context.Context, source store.Store, read func(context.Context, store.Txn) (recoveryState, error)) (recoveryState, error) {
	if source == nil {
		return recoveryState{}, errEvidence
	}
	var state recoveryState
	err := source.Txn(ctx, func(tx store.Txn) error {
		var err error
		state, err = read(ctx, tx)
		return err
	})
	if err != nil {
		return recoveryState{}, fmt.Errorf("callerkeys: read frozen authority: %w", err)
	}
	return state, nil
}

// RestoreOffline requires an independently trusted source and an isolated
// backup, both stopped and write-frozen for the entire operation. It accepts
// exact equality or one provable conditional deletion. There is no general
// replay, publication, in-memory refresh or authorization to serve traffic.
func RestoreOffline(ctx context.Context, source, target store.Store, expected RecoveryPoint) error {
	if target == nil || expected.Generation <= initialGeneration || expected.Digest == [sha256.Size]byte{} {
		return errEvidence
	}
	head, err := readFrozen(ctx, source, readState)
	if err != nil {
		return err
	}
	if head.point != expected {
		return errEvidence
	}
	return target.Txn(ctx, func(tx store.Txn) error {
		before, err := readState(ctx, tx)
		if err != nil {
			return fmt.Errorf("callerkeys: read recovery copy: %w", err)
		}
		if before.point == expected {
			return nil
		}
		if before.point.Generation != expected.Generation-1 || len(before.rows) != len(head.rows)+1 {
			return errEvidence
		}
		var removed store.Object
		for key, row := range before.rows {
			other, ok := head.rows[key]
			if !ok {
				if removed.Revision != "" {
					return errEvidence
				}
				removed = row
			} else if row.Revision != other.Revision || !bytes.Equal(row.Payload, other.Payload) {
				return errEvidence
			}
		}
		if removed.Revision == "" || !bytes.Equal(head.marker.Payload, deletionReceipt(before.marker, removed)) {
			return errEvidence
		}
		if err := tx.Delete(ctx, removed.Key, removed.Revision); err != nil {
			return fmt.Errorf("callerkeys: apply verified deletion: %w", err)
		}
		if err := tx.Put(ctx, head.marker, before.marker.Revision); err != nil {
			return fmt.Errorf("callerkeys: restore generation receipt: %w", err)
		}
		after, err := readState(ctx, tx)
		if err != nil {
			return fmt.Errorf("callerkeys: verify restored copy: %w", err)
		}
		if after.point != expected {
			return errEvidence
		}
		return nil
	})
}

func readState(ctx context.Context, tx store.Txn) (recoveryState, error) {
	state, err := readExactState(ctx, tx)
	if err != nil {
		return recoveryState{}, err
	}
	if state.legacyDelete {
		return recoveryState{}, errEvidence
	}
	return state, nil
}

func readExactState(ctx context.Context, tx store.Txn) (recoveryState, error) {
	list, ok := tx.(store.Lister)
	if !ok {
		return recoveryState{}, store.ErrNotSupported
	}
	objects, err := list.List(ctx, store.ListFilter{Kind: StoreKind})
	if err != nil {
		return recoveryState{}, err
	}
	slices.SortFunc(objects, func(a, b store.Object) int {
		if n := strings.Compare(a.Key.Namespace, b.Key.Namespace); n != 0 {
			return n
		}
		return strings.Compare(a.Key.Name, b.Key.Name)
	})
	if len(objects) == 0 || objects[0].Key != snapshotGenerationKey {
		return recoveryState{}, errEvidence
	}
	marker := objects[0]
	generation, err := parseGeneration(marker.Revision)
	if err != nil || marker.Revision != strconv.FormatUint(generation, 10) || !validMarker(marker.Payload) {
		return recoveryState{}, errEvidence
	}
	rows := make(map[store.Key]store.Object, len(objects)-1)
	ids := make(map[string]bool)
	revisions := make(map[string]bool)
	for _, row := range objects[1:] {
		var rec storedRecord
		if json.Unmarshal(row.Payload, &rec) != nil || !validRow(row, rec, generation) {
			return recoveryState{}, errEvidence
		}
		uid := rec.CallerKey.Meta.UID
		if _, found := rows[row.Key]; found || ids[uid] || revisions[row.Revision] {
			return recoveryState{}, errEvidence
		}
		ids[uid], revisions[row.Revision] = true, true
		rows[row.Key] = row
	}
	// A current row requires a Put marker. Older writers also used {}
	// for Delete, which required at least one prior Put of the removed key.
	current := revisions["ckv-"+marker.Revision]
	plain := bytes.Equal(marker.Payload, []byte("{}"))
	if current && !plain || !current && generation < initialGeneration+2+uint64(len(rows)) {
		return recoveryState{}, errEvidence
	}
	return recoveryState{legacyDelete: !current && plain, point: RecoveryPoint{generation, objectDigest(objects)}, marker: marker, rows: rows}, nil
}

func validMarker(raw []byte) bool {
	if bytes.Equal(raw, []byte("{}")) {
		return true
	}
	var r receipt
	if json.Unmarshal(raw, &r) != nil || !validHex(r.DeleteV1, sha256.Size) {
		return false
	}
	encoded, _ := json.Marshal(r)
	return bytes.Equal(raw, encoded)
}

func validHex(value string, size int) bool {
	if len(value) != size*2 || value != strings.ToLower(value) {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func validRow(row store.Object, rec storedRecord, generation uint64) bool {
	meta, spec := rec.CallerKey.Meta, rec.CallerKey.Spec
	if row.Key.Kind != StoreKind || meta.Namespace != row.Key.Namespace || meta.Name != row.Key.Name || meta.Revision != row.Revision {
		return false
	}
	for _, v := range []string{meta.Namespace, meta.Name, spec.Subject, spec.KeyPrefix} {
		if v == "" || strings.TrimSpace(v) != v {
			return false
		}
	}
	n, err := strconv.ParseUint(strings.TrimPrefix(row.Revision, "ckv-"), 10, 64)
	if err != nil || n <= initialGeneration || n > generation || row.Revision != "ckv-"+strconv.FormatUint(n, 10) {
		return false
	}
	if !strings.HasPrefix(meta.UID, "ck-") || !validHex(strings.TrimPrefix(meta.UID, "ck-"), 8) || rec.Algorithm != "sha256" || !validHex(rec.Salt, 16) || !validHex(rec.Hash, sha256.Size) {
		return false
	}
	if spec.ExpiresAt != "" {
		expiry, err := time.Parse(time.RFC3339, spec.ExpiresAt)
		if err != nil || expiry.UTC().Format(time.RFC3339) != spec.ExpiresAt {
			return false
		}
	}
	spec.Attrs = cleanAttrs(spec.Attrs)
	spec.AllowedModels = cleanModels(spec.AllowedModels)
	spec.AllowedEntries = cleanStringSlice(spec.AllowedEntries)
	spec.Description = strings.TrimSpace(spec.Description)
	rec.CallerKey.Spec = spec
	encoded, err := json.Marshal(rec)
	return err == nil && bytes.Equal(row.Payload, encoded)
}
