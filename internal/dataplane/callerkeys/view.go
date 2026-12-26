// Package callerkeys maintains a Store-free, lock-free in-memory view of
// namespace-scoped caller API keys on the data plane.
package callerkeys

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type compiledEntry struct {
	name           string
	salt           []byte
	hash           []byte
	subject        string
	attrs          map[string]string
	allowedModels  *[]string
	allowedEntries []string
	expiresAt      time.Time
}

type compiledSnapshot struct {
	version     uint64
	generation  uint64
	checkedAt   time.Time
	verified    bool
	conflicted  bool
	byNamespace map[string][]compiledEntry
}

// MaxFreshness is the longest a local CallerKey view may authorize after the
// start of its last successful check of authoritative state.
const MaxFreshness = 5 * time.Second

// View holds the latest synced caller API keys for fast, Store-free lookups.
type View struct {
	snap atomic.Pointer[compiledSnapshot]
	now  func() time.Time
}

// NewView creates an empty data-plane caller key view.
func NewView() *View {
	v := &View{now: time.Now}
	v.snap.Store(&compiledSnapshot{byNamespace: map[string][]compiledEntry{}})
	return v
}

// Version returns the latest applied snapshot version (0 before first sync).
func (v *View) Version() uint64 {
	version, _ := v.Versions()
	return version
}

// Versions returns both the content version and ordered generation of one
// applied snapshot. A zero generation denotes an uninitialized view. Expiry
// or invalidation does not reset this cursor.
func (v *View) Versions() (version, generation uint64) {
	if v != nil {
		if cur := v.snap.Load(); cur != nil {
			return cur.version, cur.generation
		}
	}
	return 0, 0
}

// Replace applies an ordered, self-consistent snapshot. checkedAt is the local
// start of the authoritative read, not the time its result was delivered.
func (v *View) Replace(snapshot syncv1.CallerKeySnapshot, checkedAt time.Time) {
	if v == nil || checkedAt.IsZero() || snapshot.Generation == 0 || snapshot.Version == 0 {
		return
	}
	current := v.snap.Load()
	if current != nil && snapshot.Generation < current.generation {
		return
	}
	if syncv1.CallerKeyContentVersion(snapshot.Keys) != snapshot.Version {
		v.Invalidate(checkedAt)
		return
	}
	if current != nil && snapshot.Generation == current.generation {
		v.Confirm(snapshot.Version, snapshot.Generation, checkedAt)
		return
	}
	byNS := make(map[string][]compiledEntry)
	for _, item := range snapshot.Keys {
		if !item.Enabled {
			continue
		}
		if item.Algorithm != "" && item.Algorithm != "sha256" {
			continue
		}
		salt, err := hex.DecodeString(item.Salt)
		if err != nil || len(salt) == 0 {
			continue
		}
		digest, err := hex.DecodeString(item.Hash)
		if err != nil || len(digest) != sha256.Size {
			continue
		}
		subject := strings.TrimSpace(item.Subject)
		if subject == "" {
			continue
		}
		var expiresAt time.Time
		if ts := strings.TrimSpace(item.ExpiresAt); ts != "" {
			parsed, err := time.Parse(time.RFC3339, ts)
			if err != nil {
				continue
			}
			expiresAt = parsed
		}
		ns := strings.TrimSpace(item.Namespace)
		if ns == "" {
			ns = "default"
		}
		var modelsCopy *[]string
		if item.AllowedModels != nil {
			cp := append([]string(nil), (*item.AllowedModels)...)
			modelsCopy = &cp
		}
		var attrsCopy map[string]string
		if len(item.Attrs) > 0 {
			attrsCopy = make(map[string]string, len(item.Attrs))
			maps.Copy(attrsCopy, item.Attrs)
		}
		byNS[ns] = append(byNS[ns], compiledEntry{
			name:           item.Name,
			salt:           salt,
			hash:           digest,
			subject:        subject,
			attrs:          attrsCopy,
			allowedModels:  modelsCopy,
			allowedEntries: append([]string(nil), item.AllowedEntries...),
			expiresAt:      expiresAt,
		})
	}
	for current := v.snap.Load(); ; current = v.snap.Load() {
		if current != nil && snapshot.Generation <= current.generation {
			v.Confirm(snapshot.Version, snapshot.Generation, checkedAt)
			return
		}
		next := &compiledSnapshot{
			version:     snapshot.Version,
			generation:  snapshot.Generation,
			checkedAt:   checkedAt,
			verified:    true,
			byNamespace: byNS,
		}
		if current != nil && !current.verified && checkedAt.Before(current.checkedAt) {
			// A delayed read may advance the floor but cannot undo a more
			// recent invalidation or extend its local freshness deadline.
			next.checkedAt, next.verified = current.checkedAt, false
		}
		if v.snap.CompareAndSwap(current, next) {
			return
		}
	}
}

// Confirm refreshes only the installed cursor. A different content version
// at the same generation latches a conflict until a newer snapshot is seen.
func (v *View) Confirm(version, generation uint64, checkedAt time.Time) {
	if version == 0 || generation == 0 || checkedAt.IsZero() {
		return
	}
	v.update(func(next *compiledSnapshot) bool {
		if generation != next.generation || next.conflicted {
			return false
		}
		if version != next.version {
			next.conflicted, next.verified = true, false
			if checkedAt.After(next.checkedAt) {
				next.checkedAt = checkedAt
			}
			return true
		}
		if !checkedAt.After(next.checkedAt) {
			return false
		}
		next.checkedAt, next.verified = checkedAt, true
		return true
	})
}

// Invalidate blocks CallerKey authentication without forgetting its cursor.
func (v *View) Invalidate(checkedAt time.Time) {
	if checkedAt.IsZero() {
		return
	}
	v.update(func(next *compiledSnapshot) bool {
		if checkedAt.Before(next.checkedAt) {
			return false
		}
		next.checkedAt, next.verified = checkedAt, false
		return true
	})
}

func (v *View) update(change func(*compiledSnapshot) bool) {
	if v == nil {
		return
	}
	for current := v.snap.Load(); ; current = v.snap.Load() {
		var next compiledSnapshot
		if current != nil {
			next = *current
		}
		if !change(&next) || v.snap.CompareAndSwap(current, &next) {
			return
		}
	}
}

// Fresh reports whether an ordered view is currently usable for CallerKey auth.
func (v *View) Fresh() bool {
	return v != nil && fresh(v.snap.Load(), v.clock())
}

func (v *View) clock() time.Time {
	if v.now != nil {
		return v.now()
	}
	return time.Now()
}

func fresh(snapshot *compiledSnapshot, now time.Time) bool {
	if snapshot == nil || !snapshot.verified {
		return false
	}
	age := now.Sub(snapshot.checkedAt)
	return age >= 0 && age < MaxFreshness
}

type useKey struct{}

// WithUse binds a split request to the exact ordered snapshot used for auth.
func WithUse(ctx context.Context, bind func(uint64, time.Time) bool) context.Context {
	return context.WithValue(ctx, useKey{}, bind)
}

// Proof returns the last verified generation and its local freshness limit.
func (v *View) Proof() (uint64, time.Time) {
	cur := v.snap.Load()
	if !fresh(cur, v.clock()) {
		return 0, time.Time{}
	}
	return cur.generation, cur.checkedAt.Add(MaxFreshness)
}

// Lookup verifies a raw caller token against active keys in namespace (scoped
// to entryID when allowedEntries is non-empty).
func (v *View) Lookup(namespace, entryID, token string) (plugin.AuthResult, bool) {
	return v.LookupContext(context.Background(), namespace, entryID, token)
}

// LookupContext additionally registers the authorization deadline when tracked.
func (v *View) LookupContext(ctx context.Context, namespace, entryID, token string) (plugin.AuthResult, bool) {
	if v == nil || token == "" {
		return plugin.AuthResult{}, false
	}
	cur := v.snap.Load()
	now := v.clock()
	if !fresh(cur, now) || len(cur.byNamespace) == 0 {
		return plugin.AuthResult{}, false
	}
	ns := strings.TrimSpace(namespace)
	if ns == "" {
		ns = "default"
	}
	entries := cur.byNamespace[ns]
	if len(entries) == 0 {
		return plugin.AuthResult{}, false
	}
	for _, candidate := range entries {
		if !candidate.expiresAt.IsZero() && !now.Before(candidate.expiresAt) {
			continue
		}
		if len(candidate.allowedEntries) > 0 && !slices.Contains(candidate.allowedEntries, entryID) {
			continue
		}
		sum := sha256.New()
		_, _ = sum.Write(candidate.salt)
		_, _ = sum.Write([]byte(token))
		if subtle.ConstantTimeCompare(sum.Sum(nil), candidate.hash) == 1 {
			if bind, ok := ctx.Value(useKey{}).(func(uint64, time.Time) bool); ok && !bind(cur.generation, candidate.expiresAt) {
				return plugin.AuthResult{}, false
			}
			attrs := meta.Attrs{}
			if len(candidate.attrs) > 0 {
				maps.Copy(attrs, candidate.attrs)
			}
			var models *[]string
			if candidate.allowedModels != nil {
				cp := append([]string(nil), (*candidate.allowedModels)...)
				models = &cp
			}
			return plugin.AuthResult{
				Subject:       meta.Subject{ID: candidate.subject, AuthDomain: "api-key"},
				Attrs:         attrs,
				AllowedModels: models,
			}, true
		}
	}
	return plugin.AuthResult{}, false
}
