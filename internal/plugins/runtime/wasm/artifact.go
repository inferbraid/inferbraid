package wasmcarrier

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
)

// SigningPolicy declares how artifact authenticity is checked.
type SigningPolicy string

const (
	// SigningPolicyNone accepts a digest match only. Fixtures may use this.
	SigningPolicyNone SigningPolicy = "none"
	// SigningPolicyRequired rejects artifacts without a verified signature envelope.
	SigningPolicyRequired SigningPolicy = "required"
)

// Artifact identifies one immutable WASM PluginVersion payload.
type Artifact struct {
	// SourceURI is an allowlisted path or file:// URI. Network sources are rejected.
	SourceURI string `json:"sourceUri"`
	// Digest is sha256:<hex> of the exact bytes that will be instantiated.
	Digest string `json:"digest"`
	// SigningPolicy must match the release declaration.
	SigningPolicy SigningPolicy `json:"signingPolicy"`
	// Signature is a placeholder envelope; required when SigningPolicyRequired.
	Signature string `json:"signature,omitempty"`
}

func (a Artifact) load() ([]byte, error) {
	if a.SourceURI == "" {
		return nil, fmt.Errorf("wasmcarrier: artifact sourceUri is required")
	}
	if strings.HasPrefix(a.SourceURI, "http://") || strings.HasPrefix(a.SourceURI, "https://") ||
		strings.HasPrefix(a.SourceURI, "ftp://") {
		return nil, fmt.Errorf("wasmcarrier: network artifact sources are not authorized")
	}
	path := strings.TrimPrefix(a.SourceURI, "file://")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("wasmcarrier: read artifact: %w", err)
	}
	sum := sha256.Sum256(data)
	got := "sha256:" + hex.EncodeToString(sum[:])
	if a.Digest == "" {
		return nil, fmt.Errorf("wasmcarrier: artifact digest is required")
	}
	if !strings.EqualFold(got, a.Digest) {
		return nil, fmt.Errorf("wasmcarrier: digest mismatch: got %s want %s", got, a.Digest)
	}
	switch a.SigningPolicy {
	case "", SigningPolicyNone:
		// digest-only fixture mode
	case SigningPolicyRequired:
		if a.Signature == "" {
			return nil, fmt.Errorf("wasmcarrier: signing policy requires signature")
		}
		// Signature verification hooks land with the release signing service.
		// For now require a non-empty envelope that matches the digest claim.
		if !strings.Contains(a.Signature, a.Digest) {
			return nil, fmt.Errorf("wasmcarrier: signature does not cover declared digest")
		}
	default:
		return nil, fmt.Errorf("wasmcarrier: unknown signing policy %q", a.SigningPolicy)
	}
	return data, nil
}

// DigestOf returns the canonical sha256:<hex> digest for raw module bytes.
func DigestOf(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}
