package plugin

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
)

var (
	// ErrVersionChanged rejects pointing an existing name@version at other bytes.
	ErrVersionChanged = errors.New("plugin: immutable version changed")
	// ErrVersionRetired prevents resurrecting a deleted version identifier.
	ErrVersionRetired = errors.New("plugin: version identifier retired")
	// ErrVersionInUse prevents deletion while a plan, warmup, or in-flight
	// request still references the version.
	ErrVersionInUse = errors.New("plugin: version still referenced")
)

// ValidateVersionKey enforces the immutable name@version identity used by all
// carriers and Admin declarations.
func ValidateVersionKey(name, version string) error {
	if strings.TrimSpace(name) == "" || strings.TrimSpace(version) == "" {
		return fmt.Errorf("plugin: name and version are required")
	}
	if strings.Contains(name, "@") || strings.Contains(version, "@") {
		return fmt.Errorf("plugin: name/version must not contain '@'")
	}
	return nil
}

// VersionKey returns a validated immutable name@version identity.
func VersionKey(name, version string) (string, error) {
	if err := ValidateVersionKey(name, version); err != nil {
		return "", err
	}
	return name + "@" + version, nil
}

// ImmutableVersion records the exact artifact bound to one name@version.
type ImmutableVersion struct {
	Name           string `json:"name"`
	Version        string `json:"version"`
	Implementation string `json:"implementationId"`
	Digest         string `json:"digest"`
}

// VersionRegistry tracks immutable version identities and their active
// references. Registering identical content twice is idempotent; changing
// content under an existing key and reusing a retired key are rejected.
type VersionRegistry struct {
	mu       sync.Mutex
	versions map[string]ImmutableVersion
	retired  map[string]struct{}
	refs     map[string]int
}

func NewVersionRegistry() *VersionRegistry {
	return &VersionRegistry{
		versions: map[string]ImmutableVersion{},
		retired:  map[string]struct{}{},
		refs:     map[string]int{},
	}
}

// Register installs one immutable version or verifies an identical repeat.
func (r *VersionRegistry) Register(version ImmutableVersion) error {
	key, err := VersionKey(version.Name, version.Version)
	if err != nil {
		return err
	}
	if version.Digest == "" {
		return fmt.Errorf("plugin: version digest is required")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, retired := r.retired[key]; retired {
		return fmt.Errorf("%w: %s", ErrVersionRetired, key)
	}
	if existing, ok := r.versions[key]; ok {
		if existing != version {
			return fmt.Errorf("%w: %s", ErrVersionChanged, key)
		}
		return nil
	}
	r.versions[key] = version
	r.refs[key] = 0
	return nil
}

// Acquire pins a registered version for a warmup or request lifetime.
func (r *VersionRegistry) Acquire(name, version string) error {
	key, err := VersionKey(name, version)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.versions[key]; !ok {
		return fmt.Errorf("plugin: unregistered version %s", key)
	}
	r.refs[key]++
	return nil
}

// Release drops one reference. Extra releases are ignored.
func (r *VersionRegistry) Release(name, version string) {
	key, err := VersionKey(name, version)
	if err != nil || r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.refs[key] > 0 {
		r.refs[key]--
	}
}

// Delete tombstones an unreferenced version. The identifier cannot be reused.
func (r *VersionRegistry) Delete(name, version string) error {
	key, err := VersionKey(name, version)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.versions[key]; !ok {
		if _, retired := r.retired[key]; retired {
			return nil
		}
		return fmt.Errorf("plugin: unknown version %s", key)
	}
	if r.refs[key] > 0 {
		return fmt.Errorf("%w: %s has %d references", ErrVersionInUse, key, r.refs[key])
	}
	delete(r.versions, key)
	r.retired[key] = struct{}{}
	return nil
}

// Get returns a copy of one registered version.
func (r *VersionRegistry) Get(name, version string) (ImmutableVersion, bool) {
	key, err := VersionKey(name, version)
	if err != nil {
		return ImmutableVersion{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out, ok := r.versions[key]
	return out, ok
}

// SignatureEnvelope binds an Ed25519 signature to the exact immutable claims
// it covers. Signature is standard base64 of the raw Ed25519 signature.
type SignatureEnvelope struct {
	KeyID     string `json:"keyId"`
	Algorithm string `json:"algorithm"`
	Signature []byte `json:"signature"`
}

// SignedArtifactClaims are the bytes covered by a signature.
type SignedArtifactClaims struct {
	Name           string `json:"name"`
	Version        string `json:"version"`
	Implementation string `json:"implementationId,omitempty"`
	Digest         string `json:"digest"`
}

// SignatureVerifier verifies a signed artifact claim using a trusted identity.
type SignatureVerifier interface {
	Verify(ctx context.Context, keyID string, message, signature []byte) error
}

// ED25519Verifier is the production verifier. Unknown key IDs fail closed.
type ED25519Verifier struct {
	PublicKeys map[string]ed25519.PublicKey
}

func (v ED25519Verifier) Verify(_ context.Context, keyID string, message, signature []byte) error {
	key, ok := v.PublicKeys[keyID]
	if !ok || len(key) != ed25519.PublicKeySize {
		return fmt.Errorf("plugin signature: unknown key %q", keyID)
	}
	if !ed25519.Verify(key, message, signature) {
		return fmt.Errorf("plugin signature: invalid signature for key %q", keyID)
	}
	return nil
}

// VerifySignedArtifact verifies digest binding and signature together. Digest
// comparison alone is integrity, not authenticity; text matching is never a
// substitute for a cryptographic signature.
func VerifySignedArtifact(ctx context.Context, verifier SignatureVerifier, envelope SignatureEnvelope, claims SignedArtifactClaims) error {
	if verifier == nil {
		return fmt.Errorf("plugin signature: no trusted verifier configured")
	}
	if envelope.Algorithm != "ed25519" {
		return fmt.Errorf("plugin signature: unsupported algorithm %q", envelope.Algorithm)
	}
	if envelope.KeyID == "" || len(envelope.Signature) != ed25519.SignatureSize {
		return fmt.Errorf("plugin signature: incomplete envelope")
	}
	if err := ValidateVersionKey(claims.Name, claims.Version); err != nil {
		return err
	}
	if !ValidDigest(claims.Digest) {
		return fmt.Errorf("plugin signature: invalid digest %q", claims.Digest)
	}
	message, err := json.Marshal(claims)
	if err != nil {
		return fmt.Errorf("plugin signature: encode claims: %w", err)
	}
	if err := verifier.Verify(ctx, envelope.KeyID, message, envelope.Signature); err != nil {
		return fmt.Errorf("plugin signature: %w", err)
	}
	return nil
}

// ValidDigest reports whether value is a lowercase sha256:<hex> digest.
func ValidDigest(value string) bool {
	if !strings.HasPrefix(value, "sha256:") {
		return false
	}
	encoded := strings.TrimPrefix(value, "sha256:")
	if len(encoded) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(encoded)
	return err == nil && encoded == strings.ToLower(encoded)
}

// DigestOf returns the canonical digest of raw bytes.
func DigestOf(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}
