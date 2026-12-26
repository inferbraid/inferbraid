package credentials

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	storeapi "github.com/inferbraid/inferbraid/sdk/go/store"
)

const (
	credentialKind             = "credential"
	encryptedVersionObjectKind = "credential_version"

	// RedactedValue replaces all caller-provided metadata values returned by Admin.
	RedactedValue = "[redacted]"
)

// Store persists credential metadata and separately encrypted immutable versions
// through the generic authoritative Store SPI.
type Store struct {
	backend storeapi.Store
	keys    KeyProvider
	random  io.Reader
}

// NewStore constructs a credential store. The key provider is intentionally
// separate from the persistence driver.
func NewStore(backend storeapi.Store, keys KeyProvider) *Store {
	return &Store{backend: backend, keys: keys, random: rand.Reader}
}

type storedVersion struct {
	VersionID string            `json:"versionId"`
	Scope     Scope             `json:"scope"`
	Masked    map[string]string `json:"maskedMetadata,omitempty"`
	Envelope  envelope          `json:"envelope"`
}

// OpenedVersion is plaintext held for the shortest possible delivery window.
type OpenedVersion struct {
	VersionID string
	Scope     Scope
	material  []byte
}

// Material returns a caller-owned copy of the plaintext.
func (v *OpenedVersion) Material() []byte {
	if v == nil {
		return nil
	}
	return append([]byte(nil), v.material...)
}

// Destroy clears the store-owned plaintext buffer.
func (v *OpenedVersion) Destroy() {
	if v == nil {
		return
	}
	clear(v.material)
	v.material = nil
}

// PutCredential implements admin.CredentialService. Every successful write
// creates a new immutable encrypted version and advances only the metadata head.
func (s *Store) PutCredential(
	ctx context.Context,
	namespace, name, expectedRevision string,
	input adminv1.CredentialWrite,
) (adminv1.Credential, error) {
	namespace = normalizeNamespace(namespace)
	if s.backend == nil {
		return adminv1.Credential{}, storeapi.ErrNotSupported
	}
	if name == "" || len(input.Material) == 0 {
		return adminv1.Credential{}, invalidArgument("credential name and material are required")
	}
	scope, err := parseScope(input.Metadata["scope"])
	if err != nil {
		return adminv1.Credential{}, invalidArgument("credential scope is invalid")
	}
	key := credentialKey(namespace, name)
	if err := s.checkExpected(ctx, key, expectedRevision); err != nil {
		return adminv1.Credential{}, err
	}

	version, err := randomID(s.random, "v-")
	if err != nil {
		return adminv1.Credential{}, err
	}
	revision, err := randomID(s.random, "rev-")
	if err != nil {
		return adminv1.Credential{}, err
	}
	versionID := VersionID(namespace, name, version)
	sealed, err := seal(ctx, s.keys, s.random, scope, versionID, input.Material)
	if err != nil {
		return adminv1.Credential{}, fmt.Errorf("credentials: encrypt version: %w", err)
	}
	masked := maskMetadata(input.Metadata, scope)
	versionPayload, err := json.Marshal(storedVersion{
		VersionID: versionID,
		Scope:     scope,
		Masked:    masked,
		Envelope:  sealed,
	})
	if err != nil {
		return adminv1.Credential{}, fmt.Errorf("credentials: encode encrypted version: %w", err)
	}

	var result adminv1.Credential
	err = s.backend.Txn(ctx, func(tx storeapi.Txn) error {
		current, err := admin.DeclarationHead(ctx, tx, key)
		switch {
		case errors.Is(err, storeapi.ErrNotFound):
			if expectedRevision != "" {
				return preconditionMismatch()
			}
			result = adminv1.Credential{
				Meta: adminv1.ResourceMeta{
					Namespace: namespace,
					Name:      name,
					UID:       "Credential/" + namespace + "/" + name,
					Revision:  revision,
				},
			}
		case err != nil:
			return err
		default:
			if expectedRevision == "" || current.Revision != expectedRevision {
				return preconditionMismatch()
			}
			if err := json.Unmarshal(current.Payload, &result); err != nil {
				return fmt.Errorf("credentials: decode metadata: %w", err)
			}
			for index := range result.Versions {
				if result.Versions[index].Status == "active" {
					result.Versions[index].Status = "superseded"
				}
			}
			result.Meta.Revision = revision
		}
		if source, ok := admin.SourceFromContext(ctx); ok {
			result.Meta.Source = source
			if source.Kind == adminv1.SourceKindCRD && source.ExternalID != "" {
				result.Meta.UID = source.ExternalID
			}
		}
		result.Versions = append([]adminv1.CredentialVersion{{
			Version: version,
			Status:  "active",
			Masked:  cloneMap(masked),
		}}, result.Versions...)
		metadataPayload, err := json.Marshal(result)
		if err != nil {
			return fmt.Errorf("credentials: encode metadata: %w", err)
		}
		src, _ := admin.SourceFromContext(ctx)
		if err := admin.GuardDeclaration(ctx, tx, key, current, src, revision, metadataPayload); err != nil {
			return err
		}
		if err := tx.Put(ctx, storeapi.Object{
			Key:      versionKey(versionID),
			Revision: "1",
			Payload:  versionPayload,
		}, ""); err != nil {
			return fmt.Errorf("credentials: persist immutable version: %w", err)
		}
		return tx.Put(ctx, storeapi.Object{
			Key:      key,
			Revision: revision,
			Payload:  metadataPayload,
		}, expectedRevision)
	})
	if err != nil {
		return adminv1.Credential{}, err
	}
	return cloneCredential(result), nil
}

// GetCredential returns redacted metadata only.
func (s *Store) GetCredential(
	ctx context.Context,
	namespace, name string,
) (adminv1.Credential, error) {
	if s.backend == nil {
		return adminv1.Credential{}, storeapi.ErrNotSupported
	}
	obj, err := s.backend.Snapshot(ctx, credentialKey(normalizeNamespace(namespace), name))
	if err != nil {
		return adminv1.Credential{}, err
	}
	var result adminv1.Credential
	if err := json.Unmarshal(obj.Payload, &result); err != nil {
		return adminv1.Credential{}, fmt.Errorf("credentials: decode metadata: %w", err)
	}
	return cloneCredential(result), nil
}

// DeleteCredential deletes only the mutable Admin metadata head. Immutable
// versions remain available to authorized undrained plans until separately
// revoked and garbage-collected.
func (s *Store) DeleteCredential(
	ctx context.Context,
	namespace, name, expectedRevision string,
) error {
	if s.backend == nil {
		return storeapi.ErrNotSupported
	}
	if expectedRevision == "" {
		return preconditionMismatch()
	}
	key := credentialKey(normalizeNamespace(namespace), name)
	return s.backend.Txn(ctx, func(tx storeapi.Txn) error {
		current, err := admin.DeclarationHead(ctx, tx, key)
		if err != nil {
			return err
		}
		if current.Revision != expectedRevision {
			return preconditionMismatch()
		}
		if err := admin.GuardDeclaration(ctx, tx, key, current, adminv1.Source{}, "", nil); err != nil {
			return err
		}
		return tx.Delete(ctx, key, expectedRevision)
	})
}

// OpenVersion consistently reads and decrypts one immutable version.
func (s *Store) OpenVersion(ctx context.Context, versionID string) (*OpenedVersion, error) {
	if s.backend == nil {
		return nil, storeapi.ErrNotSupported
	}
	obj, err := s.backend.Snapshot(ctx, versionKey(versionID))
	if err != nil {
		return nil, err
	}
	var stored storedVersion
	if err := json.Unmarshal(obj.Payload, &stored); err != nil {
		return nil, fmt.Errorf("credentials: decode encrypted version: %w", err)
	}
	if stored.VersionID != versionID {
		return nil, ErrKeyUnavailable
	}
	material, err := open(ctx, s.keys, stored.Scope, stored.VersionID, stored.Envelope)
	if err != nil {
		return nil, err
	}
	return &OpenedVersion{
		VersionID: stored.VersionID,
		Scope:     stored.Scope,
		material:  material,
	}, nil
}

// VersionID returns the exact immutable identity stored in plans.
func VersionID(namespace, name, version string) string {
	return normalizeNamespace(namespace) + "/" + name + "@" + version
}

func (s *Store) checkExpected(
	ctx context.Context,
	key storeapi.Key,
	expectedRevision string,
) error {
	current, err := s.backend.Snapshot(ctx, key)
	switch {
	case errors.Is(err, storeapi.ErrNotFound) && expectedRevision == "":
		return nil
	case errors.Is(err, storeapi.ErrNotFound):
		return preconditionMismatch()
	case err != nil:
		return err
	case expectedRevision == "" || current.Revision != expectedRevision:
		return preconditionMismatch()
	default:
		return nil
	}
}

func credentialKey(namespace, name string) storeapi.Key {
	return storeapi.Key{Namespace: namespace, Kind: credentialKind, Name: name}
}

func versionKey(versionID string) storeapi.Key {
	return storeapi.Key{
		Namespace: "_system",
		Kind:      encryptedVersionObjectKind,
		Name:      base64.RawURLEncoding.EncodeToString([]byte(versionID)),
	}
}

func randomID(random io.Reader, prefix string) (string, error) {
	value := make([]byte, 16)
	if _, err := io.ReadFull(random, value); err != nil {
		return "", fmt.Errorf("credentials: generate identity: %w", err)
	}
	return prefix + hex.EncodeToString(value), nil
}

func maskMetadata(metadata map[string]string, scope Scope) map[string]string {
	masked := make(map[string]string, len(metadata)+1)
	for key := range metadata {
		if strings.EqualFold(key, "scope") {
			continue
		}
		masked[key] = RedactedValue
	}
	masked["scope"] = scope.String()
	return masked
}

func cloneCredential(input adminv1.Credential) adminv1.Credential {
	out := input
	out.Versions = make([]adminv1.CredentialVersion, len(input.Versions))
	for index, version := range input.Versions {
		out.Versions[index] = version
		out.Versions[index].Masked = cloneMap(version.Masked)
	}
	return out
}

func cloneMap(input map[string]string) map[string]string {
	if input == nil {
		return nil
	}
	out := make(map[string]string, len(input))
	maps.Copy(out, input)
	return out
}

func normalizeNamespace(namespace string) string {
	if namespace == "" {
		return adminv1.DefaultNamespace
	}
	return namespace
}

func invalidArgument(message string) *adminv1.APIError {
	return &adminv1.APIError{
		Code:    adminv1.ErrorInvalidArgument,
		Message: message,
		Status:  http.StatusBadRequest,
	}
}

func preconditionMismatch() *adminv1.APIError {
	return &adminv1.APIError{
		Code:    adminv1.ErrorPreconditionMismatch,
		Message: "If-Match does not match the current credential revision",
		Status:  http.StatusPreconditionFailed,
	}
}

var _ admin.CredentialService = (*Store)(nil)
