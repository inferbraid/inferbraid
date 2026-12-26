package grpccarrier

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func sum(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

// Installation is supplied by the deployment, independently of the catalog.
// Manifest and Signature are the publisher's original bytes.
type Installation struct {
	Publisher                      string
	PublicKey, Manifest, Signature []byte
	ApprovedDigest                 string
	Socket                         string
	PeerUID                        uint32
	Approvals                      []MountApproval
}

// MountApproval authorizes one exact tuple. Independent lists would allow
// unintended combinations of namespaces, release groups and configurations.
type MountApproval struct {
	registry.MountScope
	ConfigSHA256 string
}

// ReleaseManifest is signed over the exact bytes returned by json.Marshal.
type ReleaseManifest struct {
	Publisher, Platform             string
	Name, Version, ImplementationID string
	Category, Contract              string
	SchemaSHA256, ArtifactSHA256    string
	Stages, Dependencies            []string
	SupportedUntil                  time.Time
}

func ReadInstallations(path string) (map[string]Installation, error) {
	if err := protected(path, false); err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open plugin approvals: %w", err)
	}
	defer file.Close()
	limited := &io.LimitedReader{R: file, N: 1<<20 + 1}
	dec := json.NewDecoder(limited)
	dec.DisallowUnknownFields()
	var records map[string]Installation
	if err := dec.Decode(&records); err != nil {
		return nil, fmt.Errorf("read plugin approvals: %w", err)
	}
	if dec.Decode(new(any)) != io.EOF || limited.N == 0 {
		return nil, fmt.Errorf("invalid or oversized plugin approvals")
	}
	return records, nil
}

// PlanIdentity binds CP approval to DP Prepare without changing the v1 wire shape.
func (f *ProtobufFactory) PlanIdentity() string {
	if f.installation == nil {
		return f.manifest.ImplementationID
	}
	return "signed-sha256:" + f.installation.ApprovedDigest
}

// ApprovesConfig checks the deployment allowlist against compiled bytes.
func (f *ProtobufFactory) ApprovesConfig(scope registry.MountScope, config []byte) bool {
	if f.installation == nil {
		return len(f.developmentScopes) == 0 || slices.Contains(f.developmentScopes, scope)
	}
	return slices.Contains(f.installation.Approvals, MountApproval{MountScope: scope, ConfigSHA256: sum(config)})
}

// BindInstallation freezes the verified deployment record before registration.
func (f *ProtobufFactory) BindInstallation(a Installation) error {
	if err := a.validate(f); err != nil {
		return err
	}
	a.PublicKey = slices.Clone(a.PublicKey)
	a.Manifest = slices.Clone(a.Manifest)
	a.Signature = slices.Clone(a.Signature)
	a.Approvals = slices.Clone(a.Approvals)
	f.installation = &a
	f.endpoint.verify = a.verifyPeer
	return nil
}

func (a Installation) validate(f *ProtobufFactory) error {
	m := f.manifest
	if len(a.PublicKey) != ed25519.PublicKeySize || a.ApprovedDigest != sum(a.Manifest) || !ed25519.Verify(a.PublicKey, a.Manifest, a.Signature) {
		return fmt.Errorf("invalid or unapproved plugin signature")
	}
	var r ReleaseManifest
	if err := json.Unmarshal(a.Manifest, &r); err != nil {
		return fmt.Errorf("decode signed manifest: %w", err)
	}
	canonical, err := json.Marshal(r)
	if err != nil || !bytes.Equal(canonical, a.Manifest) {
		return fmt.Errorf("noncanonical signed manifest")
	}
	artifact, err := hex.DecodeString(r.ArtifactSHA256)
	if err != nil || len(artifact) != sha256.Size || a.Publisher == "" || r.Publisher != a.Publisher ||
		r.Platform != "linux/"+runtime.GOARCH || r.Name != m.Name || r.Version != m.Version ||
		r.ImplementationID != m.ImplementationID || r.Category != string(m.Category) || r.Contract != m.ContractVersion ||
		!slices.Equal(r.Stages, m.Stages) || r.SchemaSHA256 != sum([]byte(m.ConfigSchema)) ||
		r.Dependencies == nil || len(r.Dependencies) != 0 || !time.Now().Before(r.SupportedUntil) {
		return fmt.Errorf("unsupported or mismatched signed plugin release")
	}
	if (m.Category == plugin.CategoryObserver || slices.Contains(m.Stages, plugin.StageRequestAdmit)) && len(a.Approvals) != 1 {
		return fmt.Errorf("process-wide plugin requires one approved configuration")
	}
	for _, approval := range a.Approvals {
		if strings.TrimSpace(approval.Resource) == "" || strings.TrimSpace(approval.MountID) == "" || strings.TrimSpace(approval.Namespace) == "" || strings.TrimSpace(approval.ReleaseGroup) == "" || !slices.Contains(m.Stages, approval.Stage) {
			return fmt.Errorf("plugin approval requires a namespace, release group, resource, mount ID and registered stage")
		}
		digest := approval.ConfigSHA256
		raw, err := hex.DecodeString(digest)
		if err != nil || len(raw) != sha256.Size || hex.EncodeToString(raw) != digest {
			return fmt.Errorf("invalid approved configuration digest")
		}
	}
	if a.PeerUID == 0 || a.PeerUID != f.endpoint.ExpectedPeerUID || a.Socket != f.endpoint.Address ||
		filepath.Clean(a.Socket) != a.Socket || filepath.Base(filepath.Dir(a.Socket)) != m.Key() || len(a.Approvals) == 0 {
		return fmt.Errorf("installation does not match plugin endpoint or lacks approved configurations")
	}
	return nil
}

// BindDevelopmentScopes freezes explicit host catalog grants before registration.
// Production uses independently signed installation records instead.
func (f *ProtobufFactory) BindDevelopmentScopes(scopes []registry.MountScope) error {
	if f.installation != nil || len(f.developmentScopes) != 0 || len(scopes) == 0 {
		return fmt.Errorf("invalid development scope binding")
	}
	for _, s := range scopes {
		if s.Namespace == "" || s.ReleaseGroup == "" || s.Resource == "" || s.MountID == "" || !slices.Contains(f.manifest.Stages, s.Stage) {
			return fmt.Errorf("incomplete development configuration scope")
		}
	}
	f.developmentScopes = slices.Clone(scopes)
	return nil
}

// ApprovesDraft requires explicit host authority even for development carriers.
func (f *ProtobufFactory) ApprovesDraft(scope registry.MountScope, config []byte) bool {
	if f.installation != nil {
		return f.installation.validate(f) == nil && f.ApprovesConfig(scope, config)
	}
	return slices.Contains(f.developmentScopes, scope)
}
