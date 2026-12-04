// Package credentials stores immutable encrypted credential versions and
// authorizes their delivery to data-plane warmup sessions.
package credentials

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"sync"
)

// Scope separates credentials used to verify caller API keys from credentials
// injected into outbound upstream requests.
type Scope string

const (
	ScopeAPIVerification  Scope = "api-key-verification"
	ScopeUpstreamOutbound Scope = "upstream-outbound"
)

// String returns the stable wire value.
func (s Scope) String() string { return string(s) }

func parseScope(value string) (Scope, error) {
	if value == "" {
		return ScopeUpstreamOutbound, nil
	}
	switch Scope(value) {
	case ScopeAPIVerification, ScopeUpstreamOutbound:
		return Scope(value), nil
	default:
		return "", fmt.Errorf("credentials: unsupported scope")
	}
}

// WrappingKey is a versioned key-encryption key supplied by a KMS adapter.
type WrappingKey struct {
	ID       string
	Material []byte
}

// KeyProvider supplies independent wrapping keys for each credential scope.
// Implementations must return 32-byte AES-256 keys.
type KeyProvider interface {
	CurrentKey(context.Context, Scope) (WrappingKey, error)
	LookupKey(context.Context, Scope, string) (WrappingKey, error)
}

// ErrKeyUnavailable is returned when encrypted material cannot be unwrapped.
var ErrKeyUnavailable = errors.New("credentials: wrapping key unavailable")

// EmptyKeyProvider is useful for fail-closed startup and warmup tests.
type EmptyKeyProvider struct{}

func (EmptyKeyProvider) CurrentKey(context.Context, Scope) (WrappingKey, error) {
	return WrappingKey{}, ErrKeyUnavailable
}

func (EmptyKeyProvider) LookupKey(context.Context, Scope, string) (WrappingKey, error) {
	return WrappingKey{}, ErrKeyUnavailable
}

// EphemeralKeyProvider keeps random test or development keys only in memory.
type EphemeralKeyProvider struct {
	mu   sync.RWMutex
	keys map[Scope]WrappingKey
}

// NewEphemeralKeyProvider creates independent random keys for both scopes.
func NewEphemeralKeyProvider() (*EphemeralKeyProvider, error) {
	provider := &EphemeralKeyProvider{keys: make(map[Scope]WrappingKey, 2)}
	for _, scope := range []Scope{ScopeAPIVerification, ScopeUpstreamOutbound} {
		material := make([]byte, 32)
		if _, err := io.ReadFull(rand.Reader, material); err != nil {
			return nil, fmt.Errorf("credentials: generate ephemeral wrapping key: %w", err)
		}
		provider.keys[scope] = WrappingKey{
			ID:       "ephemeral-" + scope.String(),
			Material: material,
		}
	}
	return provider, nil
}

// CurrentKey implements KeyProvider.
func (p *EphemeralKeyProvider) CurrentKey(_ context.Context, scope Scope) (WrappingKey, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	key, ok := p.keys[scope]
	if !ok {
		return WrappingKey{}, ErrKeyUnavailable
	}
	return cloneWrappingKey(key), nil
}

// LookupKey implements KeyProvider.
func (p *EphemeralKeyProvider) LookupKey(_ context.Context, scope Scope, id string) (WrappingKey, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	key, ok := p.keys[scope]
	if !ok || key.ID != id {
		return WrappingKey{}, ErrKeyUnavailable
	}
	return cloneWrappingKey(key), nil
}

type envelope struct {
	Algorithm      string `json:"algorithm"`
	WrappingKeyID  string `json:"wrappingKeyId"`
	WrapNonce      []byte `json:"wrapNonce"`
	WrappedDataKey []byte `json:"wrappedDataKey"`
	DataNonce      []byte `json:"dataNonce"`
	Ciphertext     []byte `json:"ciphertext"`
}

func seal(
	ctx context.Context,
	keys KeyProvider,
	random io.Reader,
	scope Scope,
	versionID string,
	material []byte,
) (envelope, error) {
	if keys == nil {
		return envelope{}, ErrKeyUnavailable
	}
	wrappingKey, err := keys.CurrentKey(ctx, scope)
	if err != nil {
		return envelope{}, fmt.Errorf("credentials: load current wrapping key: %w", ErrKeyUnavailable)
	}
	wrappingAEAD, err := newAEAD(wrappingKey.Material)
	clear(wrappingKey.Material)
	if err != nil {
		return envelope{}, err
	}
	dataKey := make([]byte, 32)
	if _, err := io.ReadFull(random, dataKey); err != nil {
		return envelope{}, fmt.Errorf("credentials: generate data key: %w", err)
	}
	defer clear(dataKey)
	dataAEAD, err := newAEAD(dataKey)
	if err != nil {
		return envelope{}, err
	}
	wrapNonce := make([]byte, wrappingAEAD.NonceSize())
	if _, err := io.ReadFull(random, wrapNonce); err != nil {
		return envelope{}, fmt.Errorf("credentials: generate wrap nonce: %w", err)
	}
	dataNonce := make([]byte, dataAEAD.NonceSize())
	if _, err := io.ReadFull(random, dataNonce); err != nil {
		return envelope{}, fmt.Errorf("credentials: generate data nonce: %w", err)
	}
	return envelope{
		Algorithm:      "AES-256-GCM",
		WrappingKeyID:  wrappingKey.ID,
		WrapNonce:      wrapNonce,
		WrappedDataKey: wrappingAEAD.Seal(nil, wrapNonce, dataKey, wrapAAD(versionID, scope)),
		DataNonce:      dataNonce,
		Ciphertext:     dataAEAD.Seal(nil, dataNonce, material, dataAAD(versionID, scope)),
	}, nil
}

func open(
	ctx context.Context,
	keys KeyProvider,
	scope Scope,
	versionID string,
	value envelope,
) ([]byte, error) {
	if value.Algorithm != "AES-256-GCM" || keys == nil {
		return nil, ErrKeyUnavailable
	}
	wrappingKey, err := keys.LookupKey(ctx, scope, value.WrappingKeyID)
	if err != nil {
		return nil, ErrKeyUnavailable
	}
	wrappingAEAD, err := newAEAD(wrappingKey.Material)
	clear(wrappingKey.Material)
	if err != nil {
		return nil, ErrKeyUnavailable
	}
	dataKey, err := wrappingAEAD.Open(nil, value.WrapNonce, value.WrappedDataKey, wrapAAD(versionID, scope))
	if err != nil {
		return nil, ErrKeyUnavailable
	}
	defer clear(dataKey)
	dataAEAD, err := newAEAD(dataKey)
	if err != nil {
		return nil, ErrKeyUnavailable
	}
	material, err := dataAEAD.Open(nil, value.DataNonce, value.Ciphertext, dataAAD(versionID, scope))
	if err != nil {
		return nil, ErrKeyUnavailable
	}
	return material, nil
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, ErrKeyUnavailable
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrKeyUnavailable
	}
	return cipher.NewGCM(block)
}

func wrapAAD(versionID string, scope Scope) []byte {
	return []byte("inferbraid/credential/dek/" + scope.String() + "/" + versionID)
}

func dataAAD(versionID string, scope Scope) []byte {
	return []byte("inferbraid/credential/material/" + scope.String() + "/" + versionID)
}

func cloneWrappingKey(key WrappingKey) WrappingKey {
	return WrappingKey{ID: key.ID, Material: append([]byte(nil), key.Material...)}
}
