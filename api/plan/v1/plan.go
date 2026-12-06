// Package planv1 defines the immutable execution plan shared by the control
// plane compiler and data plane loader.
package planv1

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
)

const (
	// SchemaVersion is the first frozen execution-plan schema version.
	SchemaVersion = "plan/v1"
	// DigestAlgorithm is the only digest encoding accepted by this version.
	DigestAlgorithm = "sha256"
	// FailurePolicyFailClosed is the default stage policy. Optional stages may
	// add a skip fallback only after the runtime enforces the semantics.
	FailurePolicyFailClosed = "fail_closed"
	// PluginContractVersion is the compiler/plugin config contract watermark.
	PluginContractVersion = "plugin/v1"
)

// Plan is the compiled immutable execution plan delivered to data planes.
// It contains resolved identities only. Declarations, runtime health, dynamic
// endpoint inventory, release IDs, wall-clock values, and secrets are excluded.
type Plan struct {
	SchemaVersion         string                    `json:"schemaVersion"`
	PluginContractVersion string                    `json:"pluginContractVersion,omitempty"`
	ReleaseGroup          string                    `json:"releaseGroup"`
	Revision              string                    `json:"revision"`
	Digest                string                    `json:"digest"`
	SelectedDeclarations  []ResourceVersion         `json:"selectedDeclarations"`
	EntryMatches          []EntryMatch              `json:"entryMatches"`
	AuthorizedRoutes      []AuthorizedRoute         `json:"authorizedRoutes"`
	Pools                 []BackendPool             `json:"pools"`
	DiscoveryBindings     []DiscoveryBinding        `json:"discoveryBindings"`
	Stages                []Stage                   `json:"stages"`
	PluginVersions        []PinnedPluginVersion     `json:"pluginVersions"`
	CredentialVersions    []PinnedCredentialVersion `json:"credentialVersions"`
	RequiredCapabilities  []CapabilityRequirement   `json:"requiredCapabilities"`

	// Capabilities and Bindings are retained for early hand-written clients.
	// New consumers use RequiredCapabilities and DiscoveryBindings.
	Capabilities []string          `json:"capabilities,omitempty"`
	Bindings     map[string]string `json:"bindings,omitempty"`
}

// Stage describes one compiled pipeline mount.
type Stage struct {
	MountID               string          `json:"mountId"`
	Scope                 string          `json:"scope"`
	Namespace             string          `json:"namespace,omitempty"`
	Category              string          `json:"category"`
	Stage                 string          `json:"stage"`
	PluginName            string          `json:"pluginName"`
	PluginVersion         string          `json:"pluginVersion"`
	Carrier               string          `json:"carrier"`
	PluginContractVersion string          `json:"pluginContractVersion,omitempty"`
	FailurePolicy         string          `json:"failurePolicy,omitempty"`
	TimeoutMillis         int64           `json:"timeoutMillis,omitempty"`
	ScoreWeight           float64         `json:"scoreWeight,omitempty"`
	Optional              bool            `json:"optional,omitempty"`
	AllowedPools          []string        `json:"allowedPools,omitempty"`
	Config                json.RawMessage `json:"config,omitempty"`

	// Deprecated compatibility fields for the foundation skeleton.
	Name       string `json:"name,omitempty"`
	PluginKey  string `json:"pluginKey,omitempty"`
	ConfigJSON []byte `json:"configJson,omitempty"`
}

// StageNamespace returns the mount namespace, defaulting old plans to the
// original single-namespace identity.
func (s Stage) StageNamespace() string {
	if s.Namespace == "" {
		return "default"
	}
	return s.Namespace
}

// ResourceVersion fixes one declaration used by compilation.
type ResourceVersion struct {
	Namespace string `json:"namespace"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Revision  string `json:"revision"`
}

// EntryMatch is a normalized listener match record.
type EntryMatch struct {
	EntryID         string `json:"entryId"`
	Namespace       string `json:"namespace"`
	Listener        string `json:"listener"`
	Host            string `json:"host"`
	PathPrefix      string `json:"pathPrefix"`
	MatchMode       string `json:"matchMode"`
	ProtocolMountID string `json:"protocolMountId"`
	AuthMode        string `json:"authMode,omitempty"`
	AuthMountID     string `json:"authMountId,omitempty"`
}

// AuthorizedRoute binds one public route key to an authorized pool set.
type AuthorizedRoute struct {
	Namespace            string       `json:"namespace,omitempty"`
	EntryID              string       `json:"entryId"`
	RouteKey             string       `json:"routeKey"`
	OperationID          string       `json:"operationId"`
	PoolTargets          []PoolTarget `json:"poolTargets"`
	RequiredCapabilities []string     `json:"requiredCapabilities"`
}

// RouteNamespace returns the route namespace, defaulting old plans to the
// original single-namespace identity.
func (r AuthorizedRoute) RouteNamespace() string {
	if r.Namespace == "" {
		return "default"
	}
	return r.Namespace
}

// PoolTarget is an ordered, weighted L1 target.
type PoolTarget struct {
	Namespace string `json:"namespace,omitempty"`
	PoolID    string `json:"poolId"`
	Weight    int32  `json:"weight"`
}

// TargetNamespace returns the pool namespace, defaulting old plans to the
// original single-namespace identity.
func (t PoolTarget) TargetNamespace() string {
	if t.Namespace == "" {
		return "default"
	}
	return t.Namespace
}

// BackendPool is a fully resolved pool description.
type BackendPool struct {
	ID                  string            `json:"id"`
	Namespace           string            `json:"namespace"`
	UID                 string            `json:"uid"`
	Kind                string            `json:"kind"`
	ProtocolMountID     string            `json:"protocolMountId"`
	UpstreamModel       string            `json:"upstreamModel,omitempty"`
	StaticEndpoints     []StaticEndpoint  `json:"staticEndpoints"`
	DiscoveryBindingID  string            `json:"discoveryBindingId,omitempty"`
	CredentialVersionID string            `json:"credentialVersionId,omitempty"`
	UpstreamAuth        string            `json:"upstreamAuth,omitempty"`
	Capabilities        map[string]string `json:"capabilities"`
}

// PoolNamespace returns the pool namespace, defaulting old plans to the
// original single-namespace identity.
func (p BackendPool) PoolNamespace() string {
	if p.Namespace == "" {
		return "default"
	}
	return p.Namespace
}

// StaticEndpoint is declared topology, not dynamic discovery inventory.
type StaticEndpoint struct {
	ID            string            `json:"id"`
	Generation    string            `json:"generation"`
	Address       string            `json:"address"`
	Selectable    bool              `json:"selectable"`
	ExclusionCode string            `json:"exclusionCode,omitempty"`
	Capabilities  map[string]string `json:"capabilities"`
}

// DiscoveryBinding fixes an immutable dynamic discovery definition.
type DiscoveryBinding struct {
	PoolUID   string `json:"poolUid"`
	BindingID string `json:"bindingId"`
}

// PinnedPluginVersion identifies an implementation, never an @builtin alias.
type PinnedPluginVersion struct {
	Namespace        string `json:"namespace"`
	Name             string `json:"name"`
	Version          string `json:"version"`
	ImplementationID string `json:"implementationId"`
}

// PinnedCredentialVersion identifies encrypted material delivered separately.
type PinnedCredentialVersion struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Version   string `json:"version"`
}

// CapabilityRequirement records a capability whose unknown value must reject
// plan preparation.
type CapabilityRequirement struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

// Clone returns an independent copy without changing the wire representation
// of the plan. Normalization is a separate operation.
func (p Plan) Clone() Plan {
	n := p
	n.SelectedDeclarations = slices.Clone(p.SelectedDeclarations)
	n.EntryMatches = slices.Clone(p.EntryMatches)
	n.AuthorizedRoutes = slices.Clone(p.AuthorizedRoutes)
	for i := range n.AuthorizedRoutes {
		n.AuthorizedRoutes[i].PoolTargets = slices.Clone(p.AuthorizedRoutes[i].PoolTargets)
		n.AuthorizedRoutes[i].RequiredCapabilities = slices.Clone(p.AuthorizedRoutes[i].RequiredCapabilities)
	}
	n.Pools = slices.Clone(p.Pools)
	for i := range n.Pools {
		pool := &n.Pools[i]
		pool.Capabilities = maps.Clone(pool.Capabilities)
		pool.StaticEndpoints = slices.Clone(pool.StaticEndpoints)
		for j := range pool.StaticEndpoints {
			ep := &pool.StaticEndpoints[j]
			ep.Capabilities = maps.Clone(ep.Capabilities)
		}
	}
	n.DiscoveryBindings = slices.Clone(p.DiscoveryBindings)
	n.Stages = slices.Clone(p.Stages)
	for i := range n.Stages {
		stage := &n.Stages[i]
		stage.AllowedPools = slices.Clone(stage.AllowedPools)
		stage.Config = slices.Clone(stage.Config)
		stage.ConfigJSON = slices.Clone(stage.ConfigJSON)
	}
	n.PluginVersions = slices.Clone(p.PluginVersions)
	n.CredentialVersions = slices.Clone(p.CredentialVersions)
	n.RequiredCapabilities = slices.Clone(p.RequiredCapabilities)
	n.Capabilities = slices.Clone(p.Capabilities)
	n.Bindings = maps.Clone(p.Bindings)
	return n
}

// Normalized returns a canonical copy. Ordered pipeline stages and route
// targets deliberately retain declaration order.
func (p Plan) Normalized() Plan {
	n := p.Clone()
	if n.SchemaVersion == "" {
		n.SchemaVersion = SchemaVersion
	}
	if n.PluginContractVersion == "" {
		n.PluginContractVersion = PluginContractVersion
	}
	n.Digest = ""
	nonNilSlices(&n)
	for i := range n.AuthorizedRoutes {
		if n.AuthorizedRoutes[i].Namespace == "" {
			n.AuthorizedRoutes[i].Namespace = "default"
		}
		for j := range n.AuthorizedRoutes[i].PoolTargets {
			if n.AuthorizedRoutes[i].PoolTargets[j].Namespace == "" {
				n.AuthorizedRoutes[i].PoolTargets[j].Namespace = "default"
			}
		}
	}
	for i := range n.Pools {
		if n.Pools[i].Namespace == "" {
			n.Pools[i].Namespace = "default"
		}
	}
	for i := range n.Stages {
		if n.Stages[i].Namespace == "" {
			n.Stages[i].Namespace = "default"
		}
		if n.Stages[i].PluginContractVersion == "" {
			n.Stages[i].PluginContractVersion = PluginContractVersion
		}
		if n.Stages[i].FailurePolicy == "" {
			n.Stages[i].FailurePolicy = FailurePolicyFailClosed
		}
		sort.Strings(n.Stages[i].AllowedPools)
	}
	sort.Slice(n.SelectedDeclarations, func(i, j int) bool {
		a, b := n.SelectedDeclarations[i], n.SelectedDeclarations[j]
		return a.Namespace+"\x00"+a.Kind+"\x00"+a.Name+"\x00"+a.Revision <
			b.Namespace+"\x00"+b.Kind+"\x00"+b.Name+"\x00"+b.Revision
	})
	sort.Slice(n.EntryMatches, func(i, j int) bool {
		a, b := n.EntryMatches[i], n.EntryMatches[j]
		return a.Listener+"\x00"+a.Host+"\x00"+a.PathPrefix+"\x00"+a.Namespace+"\x00"+a.EntryID <
			b.Listener+"\x00"+b.Host+"\x00"+b.PathPrefix+"\x00"+b.Namespace+"\x00"+b.EntryID
	})
	sort.Slice(n.AuthorizedRoutes, func(i, j int) bool {
		a, b := n.AuthorizedRoutes[i], n.AuthorizedRoutes[j]
		return a.Namespace+"\x00"+a.EntryID+"\x00"+a.RouteKey <
			b.Namespace+"\x00"+b.EntryID+"\x00"+b.RouteKey
	})
	sort.Slice(n.Pools, func(i, j int) bool {
		a, b := n.Pools[i], n.Pools[j]
		return a.Namespace+"\x00"+a.ID < b.Namespace+"\x00"+b.ID
	})
	sort.Slice(n.DiscoveryBindings, func(i, j int) bool {
		return n.DiscoveryBindings[i].PoolUID+"\x00"+n.DiscoveryBindings[i].BindingID <
			n.DiscoveryBindings[j].PoolUID+"\x00"+n.DiscoveryBindings[j].BindingID
	})
	sort.Slice(n.PluginVersions, func(i, j int) bool {
		a, b := n.PluginVersions[i], n.PluginVersions[j]
		return a.Namespace+"\x00"+a.Name+"\x00"+a.Version <
			b.Namespace+"\x00"+b.Name+"\x00"+b.Version
	})
	sort.Slice(n.CredentialVersions, func(i, j int) bool {
		a, b := n.CredentialVersions[i], n.CredentialVersions[j]
		return a.Namespace+"\x00"+a.Name+"\x00"+a.Version <
			b.Namespace+"\x00"+b.Name+"\x00"+b.Version
	})
	sort.Slice(n.RequiredCapabilities, func(i, j int) bool {
		return n.RequiredCapabilities[i].Name+"\x00"+n.RequiredCapabilities[i].Version <
			n.RequiredCapabilities[j].Name+"\x00"+n.RequiredCapabilities[j].Version
	})
	sort.Strings(n.Capabilities)
	for i := range n.AuthorizedRoutes {
		sort.Strings(n.AuthorizedRoutes[i].RequiredCapabilities)
	}
	return n
}

// CanonicalJSON returns the bytes covered by Digest. Encoding/json sorts map
// keys, and Normalized fixes defaults and unordered collections.
func (p Plan) CanonicalJSON() ([]byte, error) {
	n := p.Normalized()
	return n.marshalCanonicalJSON()
}

// marshalCanonicalJSON canonicalizes the configs of an owned, normalized plan.
func (p *Plan) marshalCanonicalJSON() ([]byte, error) {
	for i := range p.Stages {
		stage := &p.Stages[i]
		config, err := canonicalRawJSON(stage.Config)
		if err != nil {
			return nil, fmt.Errorf("canonicalize stage %q config: %w", stage.MountID, err)
		}
		stage.Config = config
		configJSON, err := canonicalRawJSON(stage.ConfigJSON)
		if err != nil {
			return nil, fmt.Errorf("canonicalize stage %q compatibility config: %w", stage.MountID, err)
		}
		stage.ConfigJSON = configJSON
	}
	b, err := json.Marshal(p)
	if err != nil {
		return nil, fmt.Errorf("marshal canonical execution plan: %w", err)
	}
	return b, nil
}

// ComputeDigest computes the lowercase sha256:<hex> plan identity.
func (p Plan) ComputeDigest() (string, error) {
	b, err := p.CanonicalJSON()
	if err != nil {
		return "", err
	}
	return digestBytes(b), nil
}

func digestBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return DigestAlgorithm + ":" + hex.EncodeToString(sum[:])
}

// WithDigest returns the normalized plan with its digest populated.
func (p Plan) WithDigest() (Plan, error) {
	n := p.Normalized()
	b, err := n.marshalCanonicalJSON()
	if err != nil {
		return Plan{}, err
	}
	n.Digest = digestBytes(b)
	return n, nil
}

func nonNilSlices(p *Plan) {
	if p.SelectedDeclarations == nil {
		p.SelectedDeclarations = []ResourceVersion{}
	}
	if p.EntryMatches == nil {
		p.EntryMatches = []EntryMatch{}
	}
	if p.AuthorizedRoutes == nil {
		p.AuthorizedRoutes = []AuthorizedRoute{}
	}
	if p.Pools == nil {
		p.Pools = []BackendPool{}
	}
	if p.DiscoveryBindings == nil {
		p.DiscoveryBindings = []DiscoveryBinding{}
	}
	if p.Stages == nil {
		p.Stages = []Stage{}
	}
	if p.PluginVersions == nil {
		p.PluginVersions = []PinnedPluginVersion{}
	}
	if p.CredentialVersions == nil {
		p.CredentialVersions = []PinnedCredentialVersion{}
	}
	if p.RequiredCapabilities == nil {
		p.RequiredCapabilities = []CapabilityRequirement{}
	}
	for i := range p.AuthorizedRoutes {
		if p.AuthorizedRoutes[i].PoolTargets == nil {
			p.AuthorizedRoutes[i].PoolTargets = []PoolTarget{}
		}
		if p.AuthorizedRoutes[i].RequiredCapabilities == nil {
			p.AuthorizedRoutes[i].RequiredCapabilities = []string{}
		}
	}
	for i := range p.Pools {
		if p.Pools[i].StaticEndpoints == nil {
			p.Pools[i].StaticEndpoints = []StaticEndpoint{}
		}
		if p.Pools[i].Capabilities == nil {
			p.Pools[i].Capabilities = map[string]string{}
		}
		for j := range p.Pools[i].StaticEndpoints {
			if p.Pools[i].StaticEndpoints[j].Capabilities == nil {
				p.Pools[i].StaticEndpoints[j].Capabilities = map[string]string{}
			}
		}
	}
}

func canonicalRawJSON(raw []byte) ([]byte, error) {
	if len(raw) == 0 {
		return raw, nil
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, err
	}
	return json.Marshal(value)
}
