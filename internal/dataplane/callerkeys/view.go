// Package callerkeys maintains a Store-free, lock-free in-memory view of
// namespace-scoped caller API keys on the data plane.
package callerkeys

import (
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
	byNamespace map[string][]compiledEntry
}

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
	if v == nil {
		return 0
	}
	if cur := v.snap.Load(); cur != nil {
		return cur.version
	}
	return 0
}

// Replace atomically installs a new caller key snapshot.
func (v *View) Replace(snapshot syncv1.CallerKeySnapshot) {
	if v == nil {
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
	v.snap.Store(&compiledSnapshot{
		version:     snapshot.Version,
		byNamespace: byNS,
	})
}

// Lookup verifies a raw caller token against active keys in namespace (scoped
// to entryID when allowedEntries is non-empty).
func (v *View) Lookup(namespace, entryID, token string) (plugin.AuthResult, bool) {
	if v == nil || token == "" {
		return plugin.AuthResult{}, false
	}
	cur := v.snap.Load()
	if cur == nil || len(cur.byNamespace) == 0 {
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
	now := v.now()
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
