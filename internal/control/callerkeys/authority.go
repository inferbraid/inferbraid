// Package callerkeys manages namespace-scoped caller API keys on the control
// plane and publishes irreversible hash snapshots for data-plane hot sync.
package callerkeys

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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

var (
	// ErrInvalidInput indicates a caller key write failed validation.
	ErrInvalidInput = errors.New("callerkeys: invalid input")
	// ErrPreconditionMismatch indicates an If-Match revision mismatch or duplicate create.
	ErrPreconditionMismatch = errors.New("callerkeys: precondition mismatch")
)

type storedRecord struct {
	CallerKey adminv1.CallerKey `json:"callerKey"`
	Algorithm string            `json:"algorithm"`
	Salt      string            `json:"salt"`
	Hash      string            `json:"hash"`
}

// Publisher receives an updated snapshot after every committed mutation.
type Publisher func(syncv1.CallerKeySnapshot)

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
	subject := strings.TrimSpace(input.Subject)
	if subject == "" {
		subject = name
	}
	expiresAt := strings.TrimSpace(input.ExpiresAt)
	if expiresAt != "" {
		parsed, err := time.Parse(time.RFC3339, expiresAt)
		if err != nil {
			return adminv1.CallerKeyWriteResponse{}, fmt.Errorf("%w: expiresAt must be RFC3339", ErrInvalidInput)
		}
		expiresAt = parsed.UTC().Format(time.RFC3339)
	}

	key := store.Key{Namespace: namespace, Kind: StoreKind, Name: name}
	var saved storedRecord
	var revealedSecret string

	err := a.store.Txn(ctx, func(tx store.Txn) error {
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

		nextRev := nextRevision(currentObj.Revision)
		enabled := true
		if existing != nil {
			enabled = existing.CallerKey.Spec.Enabled
		}
		if input.Enabled != nil {
			enabled = *input.Enabled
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

		spec := adminv1.CallerKeySpec{
			Subject:        subject,
			Attrs:          cleanAttrs(input.Attrs),
			AllowedModels:  cleanModels(input.AllowedModels),
			AllowedEntries: cleanStringSlice(input.AllowedEntries),
			KeyPrefix:      prefix,
			Enabled:        enabled,
			ExpiresAt:      expiresAt,
			Description:    strings.TrimSpace(input.Description),
		}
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

// Get returns redacted CallerKey metadata.
func (a *Authority) Get(ctx context.Context, namespace, name string) (adminv1.CallerKey, error) {
	if a == nil || a.store == nil {
		return adminv1.CallerKey{}, errors.New("callerkeys: store is unavailable")
	}
	obj, err := a.store.Snapshot(ctx, store.Key{Namespace: namespace, Kind: StoreKind, Name: name})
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
		if obj.Key.Kind != StoreKind {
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
	err := a.store.Txn(ctx, func(tx store.Txn) error {
		current, err := tx.Get(ctx, key)
		if err != nil {
			return err
		}
		if current.Revision != ifMatch {
			return ErrPreconditionMismatch
		}
		return tx.Delete(ctx, key, current.Revision)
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

// Snapshot builds a deterministic, Store-free verification snapshot for data planes.
func (a *Authority) Snapshot(ctx context.Context) (syncv1.CallerKeySnapshot, error) {
	if a == nil || a.store == nil {
		return syncv1.CallerKeySnapshot{Version: 1}, nil
	}
	lister, ok := a.store.(store.Lister)
	if !ok {
		return syncv1.CallerKeySnapshot{Version: 1}, nil
	}
	objects, err := lister.List(ctx, store.ListFilter{Kind: StoreKind})
	if err != nil {
		return syncv1.CallerKeySnapshot{}, err
	}
	entries := make([]syncv1.CallerKeyEntry, 0, len(objects))
	for _, obj := range objects {
		if obj.Key.Kind != StoreKind {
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
		Version: snapshotVersion(entries),
		Keys:    entries,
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
	snap, err := a.Snapshot(ctx)
	if err != nil {
		return
	}
	for _, pub := range pubs {
		pub(snap)
	}
}

func snapshotVersion(entries []syncv1.CallerKeyEntry) uint64 {
	if len(entries) == 0 {
		return 1
	}
	raw, _ := json.Marshal(entries)
	sum := sha256.Sum256(raw)
	v := binary.BigEndian.Uint64(sum[:8])
	if v <= 1 {
		v += 2
	}
	return v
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

func nextRevision(current string) string {
	if current == "" {
		return "1"
	}
	n, err := strconv.Atoi(current)
	if err != nil || n < 0 {
		return current + ".1"
	}
	return strconv.Itoa(n + 1)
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
