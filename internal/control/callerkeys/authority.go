// Package callerkeys manages namespace-scoped caller API keys on the control
// plane and publishes irreversible hash snapshots for data-plane hot sync.
package callerkeys

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

// StoreKind is the store object kind for namespace-scoped caller API keys.
const StoreKind = "CallerKey"

// A reserved row of the same kind lets the Store return the generation and
// all key records in one consistent List read, without a separate schema.
var snapshotGenerationKey = store.Key{Kind: StoreKind}

const initialGeneration uint64 = 1 // baseline for databases without the marker

var (
	// ErrInvalidInput indicates a caller key write failed validation.
	ErrInvalidInput = errors.New("callerkeys: invalid input")
	// ErrPreconditionMismatch indicates an If-Match revision mismatch or duplicate create.
	ErrPreconditionMismatch   = errors.New("callerkeys: precondition mismatch")
	errGenerationInitConflict = errors.New("callerkeys: concurrent generation initialization")
)

type storedRecord struct {
	CallerKey adminv1.CallerKey `json:"callerKey"`
	Algorithm string            `json:"algorithm"`
	Salt      string            `json:"salt"`
	Hash      string            `json:"hash"`
}

// Publisher receives a committed snapshot and the local start time of its
// Store read. Concurrent callbacks may be coalesced or delivered out of order.
type Publisher func(syncv1.CallerKeySnapshot, time.Time)

// Authority owns control-plane persistence and hot-sync snapshots for CallerKey
// resources.
type Authority struct {
	store store.Store

	mu         sync.RWMutex
	publishers []Publisher
}

// NewAuthority creates a CallerKey authority backed by st.
func NewAuthority(st store.Store) *Authority {
	return &Authority{store: st}
}

// AddPublisher registers a callback invoked after committed CallerKey mutations.
func (a *Authority) AddPublisher(fn Publisher) {
	if a == nil || fn == nil {
		return
	}
	a.mu.Lock()
	a.publishers = append(a.publishers, fn)
	a.mu.Unlock()
}

// Put creates, updates, or rotates one namespace-scoped CallerKey.
func (a *Authority) Put(
	ctx context.Context,
	namespace, name string,
	input adminv1.CallerKeyWrite,
	ifMatch string,
	source adminv1.Source,
) (adminv1.CallerKeyWriteResponse, error) {
	if a == nil || a.store == nil {
		return adminv1.CallerKeyWriteResponse{}, errors.New("callerkeys: store is unavailable")
	}
	namespace = strings.TrimSpace(namespace)
	name = strings.TrimSpace(name)
	if namespace == "" || name == "" {
		return adminv1.CallerKeyWriteResponse{}, fmt.Errorf("%w: namespace and name are required", ErrInvalidInput)
	}
	key := store.Key{Namespace: namespace, Kind: StoreKind, Name: name}
	var saved storedRecord
	var revealedSecret string

	err := a.mutate(ctx, nil, func(tx store.Txn, generation uint64) error {
		currentObj, err := tx.Get(ctx, key)
		var existing *storedRecord
		switch {
		case err == nil:
			if ifMatch == "" || currentObj.Revision != ifMatch {
				return ErrPreconditionMismatch
			}
			var decoded storedRecord
			if uErr := json.Unmarshal(currentObj.Payload, &decoded); uErr != nil {
				return fmt.Errorf("decode existing caller key: %w", uErr)
			}
			existing = &decoded
		case errors.Is(err, store.ErrNotFound):
			if ifMatch != "" {
				return ErrPreconditionMismatch
			}
		default:
			return err
		}

		// The prefix also distinguishes revisions written by older binaries.
		nextRev := "ckv-" + strconv.FormatUint(generation, 10)
		spec := adminv1.CallerKeySpec{Subject: name, Enabled: true}
		if existing != nil {
			spec = existing.CallerKey.Spec
		}
		if err := applyWrite(&spec, input, name); err != nil {
			return err
		}

		alg := "sha256"
		saltHex := ""
		hashHex := ""
		prefix := ""
		needNewSecret := existing == nil || input.Rotate || strings.TrimSpace(input.Secret) != ""
		if needNewSecret {
			secret := strings.TrimSpace(input.Secret)
			if secret == "" {
				generated, gErr := generateSecret()
				if gErr != nil {
					return gErr
				}
				secret = generated
			}
			sHex, hHex, hErr := hashSecret(secret)
			if hErr != nil {
				return hErr
			}
			saltHex = sHex
			hashHex = hHex
			prefix = maskPrefix(secret)
			revealedSecret = secret
		} else {
			alg = existing.Algorithm
			saltHex = existing.Salt
			hashHex = existing.Hash
			prefix = existing.CallerKey.Spec.KeyPrefix
		}

		meta := adminv1.ResourceMeta{
			Namespace: namespace,
			Name:      name,
			Revision:  nextRev,
			Source:    source,
		}
		if existing != nil && existing.CallerKey.Meta.UID != "" {
			meta.UID = existing.CallerKey.Meta.UID
		} else {
			uid, uErr := randomHex(8)
			if uErr != nil {
				return uErr
			}
			meta.UID = "ck-" + uid
		}

		spec.KeyPrefix = prefix
		saved = storedRecord{
			CallerKey: adminv1.CallerKey{Meta: meta, Spec: spec},
			Algorithm: alg,
			Salt:      saltHex,
			Hash:      hashHex,
		}
		payload, mErr := json.Marshal(saved)
		if mErr != nil {
			return fmt.Errorf("encode caller key: %w", mErr)
		}
		expected := ""
		if existing != nil {
			expected = currentObj.Revision
		}
		return tx.Put(ctx, store.Object{Key: key, Revision: nextRev, Payload: payload}, expected)
	})
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			return adminv1.CallerKeyWriteResponse{}, ErrPreconditionMismatch
		}
		return adminv1.CallerKeyWriteResponse{}, err
	}

	a.notify(ctx)
	return adminv1.CallerKeyWriteResponse{
		CallerKey: saved.CallerKey,
		Secret:    revealedSecret,
	}, nil
}

func applyWrite(spec *adminv1.CallerKeySpec, input adminv1.CallerKeyWrite, name string) error {
	if input.Subject != "" || input.SubjectSet {
		spec.Subject = strings.TrimSpace(input.Subject)
		if spec.Subject == "" {
			spec.Subject = name
		}
	}
	if input.Attrs != nil {
		spec.Attrs = cleanAttrs(input.Attrs)
	}
	if input.AllowedModels != nil || input.AllowedModelsSet {
		spec.AllowedModels = cleanModels(input.AllowedModels)
	}
	if input.AllowedEntries != nil {
		entries := cleanStringSlice(input.AllowedEntries)
		if len(input.AllowedEntries) > 0 && len(entries) == 0 {
			return fmt.Errorf("%w: allowedEntries must include a non-blank entry or be an empty array", ErrInvalidInput)
		}
		spec.AllowedEntries = entries
	}
	if input.Enabled != nil {
		spec.Enabled = *input.Enabled
	}
	switch {
	case input.ExpiresAt != "":
		parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(input.ExpiresAt))
		if err != nil {
			return fmt.Errorf("%w: expiresAt must be RFC3339", ErrInvalidInput)
		}
		spec.ExpiresAt = parsed.UTC().Format(time.RFC3339)
	case input.ExpiresAtSet:
		spec.ExpiresAt = ""
	}
	if input.Description != "" || input.DescriptionSet {
		spec.Description = strings.TrimSpace(input.Description)
	}
	return nil
}

// Get returns redacted CallerKey metadata.
func (a *Authority) Get(ctx context.Context, namespace, name string) (adminv1.CallerKey, error) {
	if a == nil || a.store == nil {
		return adminv1.CallerKey{}, errors.New("callerkeys: store is unavailable")
	}
	key := store.Key{Namespace: namespace, Kind: StoreKind, Name: name}
	if key == snapshotGenerationKey {
		return adminv1.CallerKey{}, store.ErrNotFound
	}
	obj, err := a.store.Snapshot(ctx, key)
	if err != nil {
		return adminv1.CallerKey{}, err
	}
	var rec storedRecord
	if err := json.Unmarshal(obj.Payload, &rec); err != nil {
		return adminv1.CallerKey{}, fmt.Errorf("decode caller key: %w", err)
	}
	return rec.CallerKey, nil
}

// List returns redacted CallerKey metadata for one namespace (or all when namespace == "").
func (a *Authority) List(ctx context.Context, namespace string) ([]adminv1.CallerKey, error) {
	if a == nil || a.store == nil {
		return nil, errors.New("callerkeys: store is unavailable")
	}
	lister, ok := a.store.(store.Lister)
	if !ok {
		return nil, errors.New("callerkeys: store listing is unavailable")
	}
	objects, err := lister.List(ctx, store.ListFilter{Namespace: namespace, Kind: StoreKind})
	if err != nil {
		return nil, err
	}
	out := make([]adminv1.CallerKey, 0, len(objects))
	for _, obj := range objects {
		if obj.Key.Kind != StoreKind || obj.Key == snapshotGenerationKey {
			continue
		}
		if namespace != "" && obj.Key.Namespace != namespace {
			continue
		}
		var rec storedRecord
		if err := json.Unmarshal(obj.Payload, &rec); err != nil {
			continue
		}
		out = append(out, rec.CallerKey)
	}
	slices.SortFunc(out, func(x, y adminv1.CallerKey) int {
		if c := strings.Compare(x.Meta.Namespace, y.Meta.Namespace); c != 0 {
			return c
		}
		return strings.Compare(x.Meta.Name, y.Meta.Name)
	})
	return out, nil
}

// Delete removes one CallerKey with If-Match optimistic concurrency control and
// immediately publishes the updated snapshot to data planes.
func (a *Authority) Delete(ctx context.Context, namespace, name, ifMatch string) error {
	if a == nil || a.store == nil {
		return errors.New("callerkeys: store is unavailable")
	}
	if strings.TrimSpace(ifMatch) == "" {
		return ErrPreconditionMismatch
	}
	key := store.Key{Namespace: namespace, Kind: StoreKind, Name: name}
	if key == snapshotGenerationKey {
		return store.ErrNotFound
	}
	err := a.mutate(ctx, &key, func(tx store.Txn, _ uint64) error {
		return tx.Delete(ctx, key, ifMatch)
	})
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			return ErrPreconditionMismatch
		}
		return err
	}
	a.notify(ctx)
	return nil
}

// mutate advances the Store-wide generation in the same transaction as the
// key change. All writers acquire the generation row before any key row.
func (a *Authority) mutate(ctx context.Context, deleting *store.Key, fn func(store.Txn, uint64) error) error {
	transact := func() error {
		return a.store.Txn(ctx, func(tx store.Txn) error {
			generation, err := advanceGeneration(ctx, tx, deleting)
			if err != nil {
				return err
			}
			return fn(tx, generation)
		})
	}
	if err := transact(); !errors.Is(err, errGenerationInitConflict) {
		return err
	}
	// A concurrent transaction inserted the previously absent marker. Retry
	// once, now locking the committed row.
	return transact()
}

func advanceGeneration(ctx context.Context, tx store.Txn, deleting *store.Key) (uint64, error) {
	current, err := tx.Get(ctx, snapshotGenerationKey)
	generation := initialGeneration
	switch {
	case err == nil:
		generation, err = parseGeneration(current.Revision)
		if err != nil {
			return 0, err
		}
	case !errors.Is(err, store.ErrNotFound):
		return 0, fmt.Errorf("read caller key generation: %w", err)
	}
	if generation == math.MaxUint64 {
		return 0, errors.New("callerkeys: snapshot generation exhausted")
	}
	next := store.Object{
		Key: snapshotGenerationKey, Revision: strconv.FormatUint(generation+1, 10), Payload: []byte("{}"),
	}
	// The same transaction performs the conditional delete. Failed checks
	// roll back this receipt and the generation together.
	if deleting != nil {
		removed, err := tx.Get(ctx, *deleting)
		if err != nil {
			return 0, err
		}
		next.Payload = deletionReceipt(current, removed)
	}
	if err := tx.Put(ctx, next, current.Revision); err != nil {
		if current.Revision == "" && errors.Is(err, store.ErrConflict) {
			return 0, errGenerationInitConflict
		}
		return 0, fmt.Errorf("advance caller key generation: %w", err)
	}
	return generation + 1, nil
}

func parseGeneration(revision string) (uint64, error) {
	generation, err := strconv.ParseUint(revision, 10, 64)
	if err != nil || generation <= initialGeneration {
		return 0, errors.New("callerkeys: invalid stored snapshot generation")
	}
	return generation, nil
}

// Snapshot builds a deterministic, Store-free verification snapshot for data planes.
func (a *Authority) Snapshot(ctx context.Context) (syncv1.CallerKeySnapshot, error) {
	if a == nil || a.store == nil {
		return syncv1.CallerKeySnapshot{}, errors.New("callerkeys: store is unavailable")
	}
	lister, ok := a.store.(store.Lister)
	if !ok {
		return syncv1.CallerKeySnapshot{}, errors.New("callerkeys: store listing is unavailable")
	}
	objects, err := lister.List(ctx, store.ListFilter{Kind: StoreKind})
	if err != nil {
		return syncv1.CallerKeySnapshot{}, err
	}
	entries := make([]syncv1.CallerKeyEntry, 0, len(objects))
	generation := initialGeneration
	for _, obj := range objects {
		if obj.Key.Kind != StoreKind {
			continue
		}
		if obj.Key == snapshotGenerationKey {
			generation, err = parseGeneration(obj.Revision)
			if err != nil {
				return syncv1.CallerKeySnapshot{}, err
			}
			continue
		}
		var rec storedRecord
		if err := json.Unmarshal(obj.Payload, &rec); err != nil {
			continue
		}
		if !rec.CallerKey.Spec.Enabled || rec.Salt == "" || rec.Hash == "" {
			continue
		}
		entries = append(entries, syncv1.CallerKeyEntry{
			Namespace:      rec.CallerKey.Meta.Namespace,
			Name:           rec.CallerKey.Meta.Name,
			Revision:       rec.CallerKey.Meta.Revision,
			Algorithm:      rec.Algorithm,
			Salt:           rec.Salt,
			Hash:           rec.Hash,
			Subject:        rec.CallerKey.Spec.Subject,
			Attrs:          rec.CallerKey.Spec.Attrs,
			AllowedModels:  rec.CallerKey.Spec.AllowedModels,
			AllowedEntries: rec.CallerKey.Spec.AllowedEntries,
			Enabled:        rec.CallerKey.Spec.Enabled,
			ExpiresAt:      rec.CallerKey.Spec.ExpiresAt,
		})
	}
	slices.SortFunc(entries, func(x, y syncv1.CallerKeyEntry) int {
		if c := strings.Compare(x.Namespace, y.Namespace); c != 0 {
			return c
		}
		return strings.Compare(x.Name, y.Name)
	})
	return syncv1.CallerKeySnapshot{
		Version:    syncv1.CallerKeyContentVersion(entries),
		Generation: generation,
		Keys:       entries,
	}, nil
}

// RedactPayload extracts the sanitized adminv1.CallerKey JSON from a stored
// record payload so Admin snapshots never expose salts or hashes.
func RedactPayload(raw []byte) (json.RawMessage, bool) {
	var rec storedRecord
	if err := json.Unmarshal(raw, &rec); err != nil || rec.CallerKey.Meta.Name == "" {
		return nil, false
	}
	out, err := json.Marshal(rec.CallerKey)
	if err != nil {
		return nil, false
	}
	return out, true
}

func (a *Authority) notify(ctx context.Context) {
	a.mu.RLock()
	pubs := append([]Publisher(nil), a.publishers...)
	a.mu.RUnlock()
	if len(pubs) == 0 {
		return
	}
	// A disconnected Admin client cannot undo the committed change or cancel
	// its publication. Bound the detached read so shutdown can still drain.
	publishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	observedAt := time.Now()
	snap, err := a.Snapshot(publishCtx)
	if err != nil {
		return
	}
	for _, pub := range pubs {
		pub(snap, observedAt)
	}
}

func generateSecret() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate caller key secret: %w", err)
	}
	return "ib-key-" + base64.RawURLEncoding.EncodeToString(buf), nil
}

func hashSecret(secret string) (saltHex, hashHex string, err error) {
	salt := make([]byte, 16)
	if _, err = rand.Read(salt); err != nil {
		return "", "", fmt.Errorf("generate caller key salt: %w", err)
	}
	sum := sha256.New()
	_, _ = sum.Write(salt)
	_, _ = sum.Write([]byte(secret))
	return hex.EncodeToString(salt), hex.EncodeToString(sum.Sum(nil)), nil
}

func maskPrefix(secret string) string {
	if len(secret) <= 12 {
		if len(secret) <= 4 {
			return "****"
		}
		return secret[:4] + "…"
	}
	return secret[:12] + "…"
}

func randomHex(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func cleanAttrs(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		out[k] = strings.TrimSpace(v)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func cleanModels(in *[]string) *[]string {
	if in == nil {
		return nil
	}
	out := make([]string, 0, len(*in))
	seen := make(map[string]struct{}, len(*in))
	for _, m := range *in {
		m = strings.TrimSpace(m)
		if m == "" {
			continue
		}
		if _, ok := seen[m]; ok {
			continue
		}
		seen[m] = struct{}{}
		out = append(out, m)
	}
	return &out
}

func cleanStringSlice(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, v := range in {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	return out
}
