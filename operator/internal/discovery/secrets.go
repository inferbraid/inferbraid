package discovery

import (
	"crypto/sha256"
	"encoding/hex"
	"sync"
)

// SecretWriteKey dedupes Credential projections by source identity.
// Material bytes are hashed only for equality; callers must never log plaintext.
type SecretWriteKey struct {
	SourceUID        string
	SourceGeneration int64
	SecretName       string
	SecretKey        string
}

// SecretDeduper skips unchanged Secret projections.
type SecretDeduper struct {
	mu   sync.Mutex
	seen map[SecretWriteKey]string
}

// NewSecretDeduper constructs an empty Secret write cache.
func NewSecretDeduper() *SecretDeduper {
	return &SecretDeduper{seen: map[SecretWriteKey]string{}}
}

// ShouldWrite reports whether material for key must be sent to Admin.
// When false, the previous successful write already covered this source
// declaration generation and Secret reference. The material digest is retained without retaining
// plaintext bytes.
func (d *SecretDeduper) ShouldWrite(key SecretWriteKey, material []byte) bool {
	digest := hashMaterial(material)
	d.mu.Lock()
	defer d.mu.Unlock()
	if previous, ok := d.seen[key]; ok && previous == digest {
		return false
	}
	return true
}

// Remember records a successful Secret projection. Call only after Admin
// accepts the write.
func (d *SecretDeduper) Remember(key SecretWriteKey, material []byte) {
	digest := hashMaterial(material)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.seen[key] = digest
}

// Forget drops cached state for a source UID (for example after CRD recreate).
func (d *SecretDeduper) Forget(sourceUID string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for key := range d.seen {
		if key.SourceUID == sourceUID {
			delete(d.seen, key)
		}
	}
}

func hashMaterial(material []byte) string {
	sum := sha256.Sum256(material)
	return hex.EncodeToString(sum[:])
}
