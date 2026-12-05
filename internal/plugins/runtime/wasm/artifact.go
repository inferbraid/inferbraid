package wasmcarrier

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// SigningPolicy declares how artifact authenticity is checked.
type SigningPolicy string

const (
	// SigningPolicyNone accepts a digest match only. Fixtures may use this.
	SigningPolicyNone SigningPolicy = "none"
	// SigningPolicyRequired rejects artifacts without a cryptographically
	// verified signature envelope.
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
	// Name and Version bind the signature to one immutable name@version.
	Name    string `json:"name,omitempty"`
	Version string `json:"version,omitempty"`
	// ImplementationID is the immutable implementation identity from the manifest.
	ImplementationID string `json:"implementationId,omitempty"`
	// Signature is the JSON encoding of plugin.SignatureEnvelope.
	Signature string `json:"signature,omitempty"`
	// Verifier is supplied by trusted host startup configuration; it is never
	// read from the plugin declaration.
	Verifier plugin.SignatureVerifier `json:"-"`
}

func (a Artifact) load(ctx context.Context) ([]byte, error) {
	if a.SourceURI == "" {
		return nil, fmt.Errorf("wasmcarrier: artifact sourceUri is required")
	}
	if strings.HasPrefix(a.SourceURI, "http://") || strings.HasPrefix(a.SourceURI, "https://") ||
		strings.HasPrefix(a.SourceURI, "ftp://") {
		return nil, fmt.Errorf("wasmcarrier: network artifact sources are not authorized")
	}
	path := filepath.Clean(strings.TrimPrefix(a.SourceURI, "file://"))
	if !filepath.IsAbs(path) || strings.Contains(path, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("wasmcarrier: artifact source must be a clean absolute path")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("wasmcarrier: read artifact: %w", err)
	}
	if err := a.verify(ctx, data); err != nil {
		return nil, err
	}
	return data, nil
}

// verify binds digest and, for production policy, a cryptographic signature to
// the exact module bytes and immutable version identity.
func (a Artifact) verify(ctx context.Context, data []byte) error {
	if !plugin.ValidDigest(a.Digest) {
		return fmt.Errorf("wasmcarrier: invalid artifact digest %q", a.Digest)
	}
	if got := DigestOf(data); !strings.EqualFold(got, a.Digest) {
		return fmt.Errorf("wasmcarrier: digest mismatch: got %s want %s", got, a.Digest)
	}
	switch a.SigningPolicy {
	case "", SigningPolicyNone:
		return nil
	case SigningPolicyRequired:
		if strings.TrimSpace(a.Signature) == "" {
			return fmt.Errorf("wasmcarrier: signing policy requires signature")
		}
		var envelope plugin.SignatureEnvelope
		if err := json.Unmarshal([]byte(a.Signature), &envelope); err != nil {
			return fmt.Errorf("wasmcarrier: decode signature envelope: %w", err)
		}
		return plugin.VerifySignedArtifact(ctx, a.Verifier, envelope, plugin.SignedArtifactClaims{
			Name: a.Name, Version: a.Version, Implementation: a.ImplementationID, Digest: a.Digest,
		})
	default:
		return fmt.Errorf("wasmcarrier: unknown signing policy %q", a.SigningPolicy)
	}
}

// DigestOf returns the canonical sha256:<hex> digest for raw module bytes.
func DigestOf(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}
