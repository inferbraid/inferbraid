// Package compiler validates Admin declarations and produces immutable plans.
package compiler

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"path"
	"slices"
	"sort"
	"strings"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/api/configjson"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/backendpool"
	"github.com/inferbraid/inferbraid/internal/plugins/capabilities"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

const (
	IssueInvalidDeclaration       = "invalid_declaration"
	IssueDependencyUnsatisfied    = "dependency_unsatisfied"
	IssueCrossNamespaceReference  = "cross_namespace_reference"
	IssueEntryMatchConflict       = "entry_match_conflict"
	IssueStageConflict            = "stage_conflict"
	IssueUnsupportedPoolKind      = "unsupported_pool_kind"
	IssueUnsupportedCapability    = "unsupported_capability"
	IssuePluginVersionUnavailable = "plugin_version_unavailable"
	IssueCredentialUnavailable    = "credential_version_unavailable" //nolint:gosec // Stable issue code, not a credential.
	IssueUnwiredMount             = "unwired_mount"
	IssueUnpublishableCapability  = "unpublishable_capability"
	IssueInvalidEndpoint          = "invalid_endpoint"
	IssueDuplicateEndpoint        = "duplicate_endpoint"
)

// PluginContractVersion is the watermark shared by the compiler, plugin
// manifests, and the runtime host. A declaration with another config schema
// version cannot be pinned into a publishable plan.
const PluginContractVersion = "plugin/v1"

// Capability execution states distinguish a registered factory from a mount
// that is warmed and from a stage that has a real request-path call site.
const (
	CapabilityRegistered  = "registered"
	CapabilityPreheatable = "preheatable"
	CapabilityExecutable  = "executable"
)

// CapabilityEntry is one row of the publishable capability catalog.
type CapabilityEntry struct {
	Name                 string   `json:"name"`
	Version              string   `json:"version"`
	Category             string   `json:"category"`
	Carrier              string   `json:"carrier"`
	Stages               []string `json:"stages"`
	State                string   `json:"state"`
	Publishable          bool     `json:"publishable"`
	RequiredCapabilities []string `json:"requiredCapabilities,omitempty"`
	Note                 string   `json:"note,omitempty"`
}

// CapabilityRestriction records a known factory/carrier combination that is
// deliberately not publishable in the current build.
type CapabilityRestriction struct {
	Name     string `json:"name,omitempty"`
	Category string `json:"category,omitempty"`
	Carrier  string `json:"carrier,omitempty"`
	Stage    string `json:"stage,omitempty"`
	Field    string `json:"field,omitempty"`
	Reason   string `json:"reason"`
	PlanNote string `json:"planNote,omitempty"`
}

// CapabilityCatalog is the single structured capability description used by
// the compiler, the host wiring audit, and Dashboard presets. It is derived
// from the compiler's publishable mount table rather than a second list.
type CapabilityCatalog struct {
	SchemaVersion         string                  `json:"schemaVersion"`
	PluginContractVersion string                  `json:"pluginContractVersion"`
	Plugins               []CapabilityEntry       `json:"plugins"`
	Restrictions          []CapabilityRestriction `json:"restrictions"`
}

// Compiler compiles selected declaration versions. It has no mutable state and
// can be reused concurrently.
type Compiler struct {
	registry *registry.Registry
}

// Catalog returns the current build's capability catalog. The returned value
// is a copy; callers may safely retain or serialize it.
func (c *Compiler) Catalog() CapabilityCatalog {
	out := CapabilityCatalog{
		SchemaVersion:         "control/compiler-capabilities/v1",
		PluginContractVersion: PluginContractVersion,
	}
	for _, name := range sortedBuiltinNames() {
		p := builtinPlugins[name]
		out.Plugins = append(out.Plugins, CapabilityEntry{
			Name: p.name, Version: p.version, Category: p.category, Carrier: p.carrier,
			Stages: append([]string(nil), p.stages...), State: p.executionState,
			Publishable:          p.executionState == CapabilityExecutable,
			RequiredCapabilities: append([]string(nil), p.requiredCaps...),
			Note:                 p.note,
		})
	}
	out.Plugins = append(out.Plugins, catalogOnlyPlugins...)
	if c.registry != nil {
		for _, manifest := range c.registry.List() {
			if capabilities.ExternalManifest(manifest) {
				out.Plugins = append(out.Plugins, CapabilityEntry{
					Name: manifest.Name, Version: manifest.Version, Category: string(manifest.Category),
					Carrier: string(manifest.Runtime), Stages: manifest.Stages,
					State: CapabilityExecutable, Publishable: true,
				})
			}
		}
	}
	out.Restrictions = append([]CapabilityRestriction(nil), catalogRestrictions...)
	return out
}

// Input is a consistent set of immutable declaration versions selected for a
// candidate release. Compile only follows dependencies inside this set.
type Input struct {
	ReleaseGroup string
	Revision     string
	// StrictEntryAuth rejects legacy Entry declarations without an explicit
	// public or trusted mode. Development callers may leave this false while
	// migrating existing declarations.
	StrictEntryAuth bool
	Entries         []adminv1.Entry
	Routes          []adminv1.ModelRoute
	Pools           []adminv1.BackendPool
	Plugins         []adminv1.PluginVersion
	Credentials     []adminv1.Credential
	// HostCapabilities is the live Core wire inventory. External plugins
	// are checked against their carrier's narrower set, not this map.
	// Nil omits the inventory check for implicit compiler requirements.
	HostCapabilities map[string]string
}

// New constructs a declaration compiler.
func New() *Compiler { return &Compiler{} }

// NewWithRegistry adds trusted deployment registrations to the compiler.
func NewWithRegistry(reg *registry.Registry) *Compiler { return &Compiler{registry: reg} }

// Compile validates the dependency closure and returns a digested plan.
// Validation failures are returned as structured issues and never as a partial
// executable plan.
func (c *Compiler) Compile(ctx context.Context, in Input) (planv1.Plan, []adminv1.Issue) {
	if err := ctx.Err(); err != nil {
		return planv1.Plan{}, []adminv1.Issue{issue(IssueInvalidDeclaration, "", "", err.Error())}
	}
	state := compileState{
		input:       in,
		registry:    c.registry,
		pools:       make(map[string]adminv1.BackendPool),
		plugins:     make(map[string]adminv1.PluginVersion),
		credentials: make(map[string]adminv1.Credential),
		pinned:      make(map[string]planv1.PinnedPluginVersion),
		pinnedCreds: make(map[string]planv1.PinnedCredentialVersion),
		required:    make(map[string]string),
	}
	state.indexDeclarations()
	state.compile()
	if len(state.issues) != 0 {
		return planv1.Plan{}, state.issues
	}
	plan, err := state.plan.WithDigest()
	if err != nil {
		return planv1.Plan{}, []adminv1.Issue{
			issue(IssueInvalidDeclaration, "", "", fmt.Sprintf("compute plan digest: %v", err)),
		}
	}
	return plan, nil
}

type compileState struct {
	input       Input
	registry    *registry.Registry
	plan        planv1.Plan
	issues      []adminv1.Issue
	pools       map[string]adminv1.BackendPool
	plugins     map[string]adminv1.PluginVersion
	credentials map[string]adminv1.Credential
	pinned      map[string]planv1.PinnedPluginVersion
	pinnedCreds map[string]planv1.PinnedCredentialVersion
	required    map[string]string
	usedPools   map[string]struct{}
	usedCreds   map[string]struct{}
	entries     map[string]adminv1.Entry
}

func (s *compileState) indexDeclarations() {
	for _, pool := range s.input.Pools {
		s.pools[resourceKey(pool.Meta.Namespace, pool.Meta.Name)] = pool
	}
	for _, plugin := range s.input.Plugins {
		version := plugin.Spec.Version
		if version == "" {
			version = plugin.Meta.Revision
		}
		s.plugins[pluginKey(plugin.Meta.Namespace, plugin.Meta.Name, version)] = plugin
	}
	for _, credential := range s.input.Credentials {
		s.credentials[resourceKey(credential.Meta.Namespace, credential.Meta.Name)] = credential
	}
}

func (s *compileState) compile() {
	s.plan = planv1.Plan{
		SchemaVersion: planv1.SchemaVersion,
		ReleaseGroup:  defaultString(s.input.ReleaseGroup, adminv1.DefaultReleaseGroup),
		Revision:      s.input.Revision,
	}
	s.usedPools = make(map[string]struct{})
	s.usedCreds = make(map[string]struct{})
	s.entries = make(map[string]adminv1.Entry)

	if s.input.Revision == "" {
		s.addIssue(IssueInvalidDeclaration, "release", "revision", "candidate revision is required")
	}
	s.selectEntries()
	s.compileRoutes()
	s.compilePools()
	s.finishPlan()
}

func (s *compileState) selectEntries() {
	type matchOwner struct {
		resource string
	}
	matches := make(map[string]matchOwner)
	for _, entry := range s.input.Entries {
		ns := defaultString(entry.Meta.Namespace, adminv1.DefaultNamespace)
		group := defaultString(entry.Spec.ReleaseGroup, adminv1.DefaultReleaseGroup)
		resource := resourceName("Entry", ns, entry.Meta.Name)
		if group != s.plan.ReleaseGroup {
			s.addIssue(
				IssueDependencyUnsatisfied,
				resource,
				"spec.releaseGroup",
				fmt.Sprintf("entry belongs to release group %q, not %q", group, s.plan.ReleaseGroup),
			)
			continue
		}
		if entry.Meta.Name == "" || entry.Meta.Revision == "" {
			s.addIssue(IssueInvalidDeclaration, resource, "meta", "entry name and revision are required")
			continue
		}
		entry.Meta.Namespace = ns
		entry.Spec.ReleaseGroup = group
		entry.Spec.Listener = defaultString(entry.Spec.Listener, "data")
		entry.Spec.PathPrefix = normalizePath(entry.Spec.PathPrefix)
		entry.Spec.MatchMode = defaultString(entry.Spec.MatchMode, "by_model")
		entry.Spec.Host = strings.ToLower(strings.TrimSpace(entry.Spec.Host))
		if !validMatchMode(entry.Spec.MatchMode) {
			s.addIssue(IssueInvalidDeclaration, resource, "spec.matchMode", "unsupported match mode")
		}
		switch entry.AuthMode {
		case "public":
			if entry.Spec.PrimaryAuth == nil || strings.TrimSpace(entry.Spec.PrimaryAuth.Active) == "" {
				s.addIssue(
					IssueInvalidDeclaration,
					resource,
					"spec.primaryAuth",
					"authMode public requires an active primary authentication plugin",
				)
			}
		case "trusted":
			if entry.Spec.PrimaryAuth == nil && len(entry.Spec.AuthPipeline) > 0 {
				s.addIssue(
					IssueInvalidDeclaration,
					resource,
					"spec.authPipeline",
					"authMode trusted with anonymous callers cannot mount authPipeline without primaryAuth",
				)
			}
		case "":
			if s.input.StrictEntryAuth {
				s.addIssue(
					IssueInvalidDeclaration,
					resource,
					"authMode",
					"authMode must be explicitly public or trusted",
				)
			}
		default:
			s.addIssue(
				IssueInvalidDeclaration,
				resource,
				"authMode",
				fmt.Sprintf("unsupported authMode %q; use public or trusted", entry.AuthMode),
			)
		}
		matchKey := entry.Spec.Listener + "\x00" + entry.Spec.Host + "\x00" + entry.Spec.PathPrefix
		if owner, ok := matches[matchKey]; ok {
			s.addIssue(
				IssueEntryMatchConflict,
				resource,
				"spec.host",
				fmt.Sprintf("listener, host, and path conflict with %s", owner.resource),
			)
		} else {
			matches[matchKey] = matchOwner{resource: resource}
		}
		s.entries[resourceKey(ns, entry.Meta.Name)] = entry
		s.selectDeclaration(entry.Meta, "Entry", entry.Meta.Name)

		protocol, ok := s.compileMount(ns, entry.Spec.Protocol, mountContext{
			mountID:   scopedName(ns, "entry-"+entry.Meta.Name) + "-protocol",
			scope:     scopedResource(ns, "entry/"+entry.Meta.Name),
			stage:     "Decode",
			category:  "protocol",
			resource:  resource,
			field:     "spec.protocol",
			namespace: ns,
		})
		if ok {
			s.plan.Stages = append(s.plan.Stages, protocol)
		}
		authMountID := ""
		if entry.Spec.PrimaryAuth != nil {
			auth, authOK := s.compileMount(ns, *entry.Spec.PrimaryAuth, mountContext{
				mountID:   scopedName(ns, "entry-"+entry.Meta.Name) + "-auth",
				scope:     scopedResource(ns, "entry/"+entry.Meta.Name),
				stage:     "Authenticate",
				category:  "auth",
				resource:  resource,
				field:     "spec.primaryAuth",
				namespace: ns,
			})
			if authOK {
				authMountID = auth.MountID
				s.plan.Stages = append(s.plan.Stages, auth)
			}
		}
		for i, mount := range entry.Spec.AuthPipeline {
			s.compileEntryAuxiliaryMount(
				ns,
				mount,
				resource,
				fmt.Sprintf("spec.authPipeline[%d]", i),
				mountID(mount, scopedName(ns, "entry-"+entry.Meta.Name)+"-auth-pipeline", i),
				"auth",
				[]string{"Verify", "Enrich"},
				scopedResource(ns, "entry/"+entry.Meta.Name),
			)
		}
		for i, mount := range entry.Spec.ObserverPlugins {
			s.compileEntryAuxiliaryMount(
				ns,
				mount,
				resource,
				fmt.Sprintf("spec.observerPlugins[%d]", i),
				mountID(mount, scopedName(ns, "entry-"+entry.Meta.Name)+"-observer", i),
				"observer",
				[]string{"ConsumeEvents"},
				scopedResource(ns, "entry/"+entry.Meta.Name),
			)
		}
		s.plan.EntryMatches = append(s.plan.EntryMatches, planv1.EntryMatch{
			EntryID:         entry.Meta.Name,
			Namespace:       ns,
			Listener:        entry.Spec.Listener,
			Host:            entry.Spec.Host,
			PathPrefix:      entry.Spec.PathPrefix,
			MatchMode:       entry.Spec.MatchMode,
			ProtocolMountID: protocol.MountID,
			AuthMode:        entry.AuthMode,
			AuthMountID:     authMountID,
		})
	}
}

func (s *compileState) compileRoutes() {
	for _, route := range s.input.Routes {
		ns := defaultString(route.Meta.Namespace, adminv1.DefaultNamespace)
		entryID := route.EntryID
		entry, selected := s.entries[resourceKey(ns, entryID)]
		if !selected {
			s.addIssue(
				IssueDependencyUnsatisfied,
				resourceName("ModelRoute", ns, route.Meta.Name),
				"entryId",
				fmt.Sprintf("entry %q is not selected for this release group", entryID),
			)
			continue
		}
		resource := resourceName("ModelRoute", ns, route.Meta.Name)
		if route.Meta.Name == "" || route.Meta.Revision == "" {
			s.addIssue(IssueInvalidDeclaration, resource, "meta", "route name and revision are required")
			continue
		}
		routeKey := route.Spec.RouteKey
		if routeKey == "" {
			routeKey = route.Spec.Model
		}
		if routeKey == "" {
			routeKey = route.Meta.Name
		}
		if entry.Spec.MatchMode == "by_model" && route.Spec.Model == "" {
			s.addIssue(IssueInvalidDeclaration, resource, "spec.model", "model is required for by_model entries")
		}
		if len(route.Spec.Targets) == 0 {
			s.addIssue(IssueDependencyUnsatisfied, resource, "spec.targets", "at least one pool target is required")
		}
		s.selectDeclaration(route.Meta, "ModelRoute", route.Meta.Name)

		targets := make([]planv1.PoolTarget, 0, len(route.Spec.Targets))
		weights := make(map[string]int64, len(route.Spec.Targets))
		allowedPools := make([]string, 0, len(route.Spec.Targets))
		for i, target := range route.Spec.Targets {
			poolName, ok := localReference(ns, target.Pool)
			if !ok {
				s.addIssue(
					IssueCrossNamespaceReference,
					resource,
					fmt.Sprintf("spec.targets[%d].pool", i),
					"pool reference must stay in the route namespace",
				)
				continue
			}
			if target.Weight < 0 {
				s.addIssue(IssueInvalidDeclaration, resource, fmt.Sprintf("spec.targets[%d].weight", i), "weight cannot be negative")
			}
			pool, exists := s.pools[resourceKey(ns, poolName)]
			if !exists {
				s.addIssue(
					IssueDependencyUnsatisfied,
					resource,
					fmt.Sprintf("spec.targets[%d].pool", i),
					fmt.Sprintf("pool %q is not selected", poolName),
				)
				continue
			}
			if route.Spec.OperationID == "openai.responses" || entry.Spec.Protocol.Active == "openai-responses@builtin" || pool.Spec.Protocol.Active == "openai-responses@builtin" {
				if route.Spec.OperationID != "openai.responses" || entry.Spec.Protocol.Active != "openai-responses@builtin" || pool.Spec.Protocol.Active != "openai-responses@builtin" || pool.Spec.Capabilities["operation"] != "openai.responses" || pool.Spec.Capabilities["pathRewrite"] != "" {
					s.addIssue(IssueUnpublishableCapability, resource, "spec.operationId", "openai-responses requires matching entry, route and pool")
				}
			}
			if route.Spec.OperationID == "rerank.v1" || entry.Spec.Protocol.Active == "rerank@builtin" || pool.Spec.Protocol.Active == "rerank@builtin" {
				if route.Spec.OperationID != "rerank.v1" || entry.Spec.Protocol.Active != "rerank@builtin" || pool.Spec.Protocol.Active != "rerank@builtin" || pool.Spec.Capabilities["operation"] != "rerank.v1" || pool.Spec.Capabilities["streaming"] == "true" || pool.Spec.Capabilities["pathRewrite"] != "" {
					s.addIssue(IssueUnpublishableCapability, resource, "spec.operationId", "rerank requires matching entry, route and pool")
				}
			}
			if route.Spec.OperationID == "gemini.generateContent" || entry.Spec.Protocol.Active == "gemini@builtin" || pool.Spec.Protocol.Active == "gemini@builtin" {
				if route.Spec.OperationID != "gemini.generateContent" || entry.Spec.Protocol.Active != "gemini@builtin" || pool.Spec.Protocol.Active != "gemini@builtin" || pool.Spec.Capabilities["operation"] != "gemini.generateContent" || pool.Spec.Capabilities["pathRewrite"] != "" {
					s.addIssue(IssueUnpublishableCapability, resource, "spec.operationId", "gemini requires matching entry, route and pool")
				}
			}
			const messagesMount = "anthropic-messages@builtin"
			if route.Spec.OperationID == "anthropic.messages" || entry.Spec.Protocol.Active == messagesMount || pool.Spec.Protocol.Active == messagesMount {
				if route.Spec.OperationID != "anthropic.messages" || entry.Spec.Protocol.Active != messagesMount || pool.Spec.Protocol.Active != messagesMount || pool.Spec.Capabilities["operation"] != "anthropic.messages" || pool.Spec.Capabilities["pathRewrite"] != "" {
					s.addIssue(IssueUnpublishableCapability, resource, "spec.operationId", "messages requires matching entry, route and pool")
				}
			}
			const embeddingMount = "openai-embeddings@builtin"
			if route.Spec.OperationID == "openai.embeddings" || entry.Spec.Protocol.Active == embeddingMount || pool.Spec.Protocol.Active == embeddingMount {
				if route.Spec.OperationID != "openai.embeddings" || entry.Spec.Protocol.Active != embeddingMount || pool.Spec.Protocol.Active != embeddingMount || pool.Spec.Capabilities["operation"] != "openai.embeddings" || pool.Spec.Capabilities["streaming"] == "true" || pool.Spec.Capabilities["pathRewrite"] != "" {
					s.addIssue(IssueUnpublishableCapability, resource, "spec.operationId", "embeddings requires matching non-streaming entry, route and pool")
				}
			}
			s.validateRoutePoolCapabilities(resource, route.Spec, pool)
			if _, duplicate := weights[poolName]; duplicate {
				s.addIssue(IssueInvalidDeclaration, resource, fmt.Sprintf("spec.targets[%d].pool", i),
					fmt.Sprintf("pool %q is listed more than once", poolName))
				continue
			}
			s.usedPools[resourceKey(ns, poolName)] = struct{}{}
			targets = append(targets, planv1.PoolTarget{Namespace: ns, PoolID: poolName, Weight: target.Weight})
			weights[poolName] = int64(target.Weight)
			allowedPools = append(allowedPools, ns+"/"+poolName)
		}

		s.compileRoutePipeline(ns, entryID, routeKey, resource, route.Spec)
		if len(route.Spec.Targets) != 0 {
			hasPositiveWeight := false
			for _, weight := range weights {
				if weight > 0 {
					hasPositiveWeight = true
					break
				}
			}
			if !hasPositiveWeight {
				s.addIssue(IssueInvalidDeclaration, resource, "spec.targets",
					"at least one pool target must have a positive weight")
			}
			selectMount := adminv1.PluginMount{
				Active: "weighted@builtin",
				Config: mustJSON(map[string]any{"weights": weights}),
			}
			selectField := "spec.targets"
			if explicit := route.Spec.L1Pipeline.Select; len(explicit) != 0 {
				if len(explicit) > 1 {
					s.addIssue(IssueStageConflict, resource, "spec.l1Pipeline.select",
						"only one explicit L1 Select stage is allowed")
				} else {
					selectMount = explicit[0]
					selectField = "spec.l1Pipeline.select[0]"
					resolved, selected := s.resolvePlugin(ns, selectMount.Active)
					if selectMount.Active != "weighted@builtin" && (!selected || resolved.carrier != "grpc") {
						s.addIssue(IssueUnpublishableCapability, resource, selectField,
							"explicit L1 Select requires weighted@builtin or a registered gRPC selector")
					} else if selectMount.Active == "weighted@builtin" && !sameWeights(selectMount.Config, weights) {
						s.addIssue(IssueStageConflict, resource, selectField+".config.weights",
							"explicit Select weights must match the authorized pool targets")
					}
				}
			}
			binding := PipelineScope(ns, s.plan.ReleaseGroup, routeKey, entryID, "Select", 0, selectMount)
			stage, ok := s.compileMount(ns, selectMount, mountContext{
				mountID: binding.MountID, scope: binding.Resource,
				stage:        "Select",
				category:     "l1",
				resource:     resource,
				field:        selectField,
				namespace:    ns,
				allowedPools: allowedPools,
			})
			if ok {
				s.plan.Stages = append(s.plan.Stages, stage)
			}
		}

		required := append([]string(nil), route.Spec.RequiredCapabilities...)
		if route.Spec.OperationID == "openai.chat" && !contains(required, capabilities.Chat) {
			required = append(required, capabilities.Chat)
		}
		if allTargetsSupport(targets, s.pools, ns, "streaming") && !contains(required, "streaming") {
			required = append(required, "streaming")
		}
		sort.Strings(required)
		s.plan.AuthorizedRoutes = append(s.plan.AuthorizedRoutes, planv1.AuthorizedRoute{
			Namespace:            ns,
			EntryID:              entryID,
			RouteKey:             routeKey,
			OperationID:          route.Spec.OperationID,
			PoolTargets:          targets,
			RequiredCapabilities: required,
		})
	}
}

func (s *compileState) compileRoutePipeline(
	namespace, entryID, routeKey, resource string,
	spec adminv1.ModelRouteSpec,
) {
	stages := []struct {
		name   string
		field  string
		mounts []adminv1.PluginMount
	}{
		{name: "RequestAdmit", field: "requestAdmitPipeline", mounts: spec.RequestAdmitPipeline},
		{name: "Match", field: "l1Pipeline.match", mounts: spec.L1Pipeline.Match},
		{name: "Filter", field: "l1Pipeline.filter", mounts: spec.L1Pipeline.Filter},
		{name: "Admit", field: "l1Pipeline.admit", mounts: spec.L1Pipeline.Admit},
		{name: "Failover", field: "l1Pipeline.failover", mounts: spec.L1Pipeline.Failover},
	}
	for _, stage := range stages {
		for i, mount := range stage.mounts {
			binding := PipelineScope(namespace, s.plan.ReleaseGroup, routeKey, entryID, stage.name, i, mount)
			compiled, ok := s.compileMount(namespace, mount, mountContext{
				mountID: binding.MountID, scope: binding.Resource,
				stage:     stage.name,
				category:  "l1",
				resource:  resource,
				field:     fmt.Sprintf("spec.%s[%d]", stage.field, i),
				namespace: namespace,
			})
			if ok {
				s.plan.Stages = append(s.plan.Stages, compiled)
			}
		}
	}
}

func (s *compileState) compilePools() {
	keys := make([]string, 0, len(s.usedPools))
	for key := range s.usedPools {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		pool := s.pools[key]
		ns := defaultString(pool.Meta.Namespace, adminv1.DefaultNamespace)
		resource := resourceName("BackendPool", ns, pool.Meta.Name)
		if pool.Meta.Revision == "" || pool.Meta.UID == "" {
			s.addIssue(IssueInvalidDeclaration, resource, "meta", "pool revision and UID are required")
		}
		if pool.Spec.Kind != "self_hosted" && pool.Spec.Kind != backendpool.External {
			s.addIssue(IssueUnsupportedPoolKind, resource, "spec.kind", "pool kind must be self_hosted or external")
		}
		if pool.Spec.Kind == backendpool.External {
			s.issues = append(s.issues, ValidateExternalPoolSpec(ns, pool.Meta.Name, pool.Spec)...)
		} else {
			s.validateDiscovery(resource, pool)
			s.validateEndpoints(resource, pool)
		}
		if pool.Spec.CredentialRef == "" && pool.Spec.UpstreamAuth != "none" {
			s.addIssue(
				IssueCredentialUnavailable,
				resource,
				"spec.credentialRef",
				"a credential reference or explicit upstreamAuth none is required",
			)
		}
		s.selectDeclaration(pool.Meta, "BackendPool", pool.Meta.Name)

		credentialVersionID := ""
		if pool.Spec.CredentialRef != "" {
			credentialName, ok := localReference(ns, pool.Spec.CredentialRef)
			if !ok {
				s.addIssue(
					IssueCrossNamespaceReference,
					resource,
					"spec.credentialRef",
					"credential reference must stay in the pool namespace",
				)
			} else if credential, exists := s.credentials[resourceKey(ns, credentialName)]; !exists {
				s.addIssue(
					IssueCredentialUnavailable,
					resource,
					"spec.credentialRef",
					fmt.Sprintf("credential %q is not selected", credentialName),
				)
			} else if version, ok := activeCredentialVersion(credential); !ok {
				s.addIssue(
					IssueCredentialUnavailable,
					resource,
					"spec.credentialRef",
					fmt.Sprintf("credential %q has no active version", credentialName),
				)
			} else {
				credentialVersionID = ns + "/" + credentialName + "@" + version
				s.usedCreds[resourceKey(ns, credentialName)] = struct{}{}
				pinned := planv1.PinnedCredentialVersion{
					Namespace: ns,
					Name:      credentialName,
					Version:   version,
				}
				s.pinnedCreds[pluginKey(ns, credentialName, version)] = pinned
			}
		}

		protocol, protocolOK := s.compileMount(ns, pool.Spec.Protocol, mountContext{
			mountID:   scopedName(ns, pool.Meta.Name) + "-protocol",
			scope:     scopedResource(ns, "pool/"+pool.Meta.Name),
			stage:     "EncodeUpstream",
			category:  "protocol",
			resource:  resource,
			field:     "spec.protocol",
			namespace: ns,
		})
		if pool.Spec.Kind == "self_hosted" {
			s.compilePoolPipeline(ns, resource, pool)
		}
		if len(pool.Spec.MetricsCollectors) > 1 {
			s.addIssue(IssueStageConflict, resource, "spec.metricsCollectors", "only one metrics source is supported per pool")
		}
		for i, mount := range pool.Spec.MetricsCollectors {
			if mount.Active == "vllm@builtin" || mount.Active == "sglang@builtin" {
				if len(pool.Spec.StaticEndpoints) > backendpool.MaxEngineEndpoints {
					s.addIssue(IssueUnpublishableCapability, resource, "spec.metricsCollectors", fmt.Sprintf("engine collection supports at most %d static endpoints", backendpool.MaxEngineEndpoints))
				}
				var config map[string]json.RawMessage
				if pool.Spec.Kind != "self_hosted" || len(pool.Spec.StaticEndpoints) == 0 || (len(mount.Config) > 0 && (json.Unmarshal(mount.Config, &config) != nil || len(config) > 0)) {
					s.addIssue(IssueUnpublishableCapability, resource, "spec.metricsCollectors", "engine collection requires static self-hosted endpoints and default settings")
				}
			}
			s.compileEntryAuxiliaryMount(
				ns,
				mount,
				resource,
				fmt.Sprintf("spec.metricsCollectors[%d]", i),
				mountID(mount, scopedName(ns, pool.Meta.Name)+"-metrics", i),
				"metrics_collector",
				[]string{"CollectSignals"},
				scopedResource(ns, "pool/"+pool.Meta.Name),
			)
		}
		if protocolOK {
			s.plan.Stages = append(s.plan.Stages, protocol)
		}

		staticEndpoints := make([]planv1.StaticEndpoint, 0, len(pool.Spec.StaticEndpoints))
		for _, endpoint := range pool.Spec.StaticEndpoints {
			caps := cloneMap(endpoint.Capabilities)
			staticEndpoints = append(staticEndpoints, planv1.StaticEndpoint{
				ID:            endpoint.ID,
				Generation:    endpoint.Generation,
				Address:       endpoint.Address,
				Selectable:    endpoint.Selectable,
				ExclusionCode: endpoint.ExclusionCode,
				Capabilities:  caps,
			})
		}
		bindingID := ""
		if pool.Spec.Discovery != nil {
			bindingID = pool.Spec.Discovery.EffectiveBindingID(pool.Meta.UID)
			s.plan.DiscoveryBindings = append(s.plan.DiscoveryBindings, planv1.DiscoveryBinding{
				PoolUID: pool.Meta.UID, BindingID: bindingID,
			})
			s.required[capabilities.DynamicDiscovery] = capabilities.PlanVersion1
		}
		if len(staticEndpoints) != 0 {
			s.required[capabilities.StaticEndpoints] = capabilities.PlanVersion1
		}
		s.plan.Pools = append(s.plan.Pools, planv1.BackendPool{
			ID:                  pool.Meta.Name,
			Namespace:           ns,
			UID:                 pool.Meta.UID,
			Kind:                pool.Spec.Kind,
			ProtocolMountID:     protocol.MountID,
			UpstreamModel:       pool.Spec.UpstreamModel,
			StaticEndpoints:     staticEndpoints,
			DiscoveryBindingID:  bindingID,
			CredentialVersionID: credentialVersionID,
			UpstreamAuth:        pool.Spec.UpstreamAuth,
			Capabilities:        cloneMap(pool.Spec.Capabilities),
		})
	}
}

func (s *compileState) compilePoolPipeline(namespace, resource string, pool adminv1.BackendPool) {
	scope := scopedResource(namespace, "pool/"+pool.Meta.Name)
	poolPrefix := scopedName(namespace, pool.Meta.Name)
	hasExplicit := len(pool.Spec.L2Pipeline.Filter) != 0 ||
		len(pool.Spec.L2Pipeline.Score) != 0 ||
		len(pool.Spec.L2Pipeline.Pick) != 0 ||
		len(pool.Spec.L2Pipeline.PostSchedule) != 0
	if !hasExplicit && (len(pool.Spec.StaticEndpoints) > 1 || pool.Spec.Discovery != nil) {
		field := "spec.staticEndpoints"
		if pool.Spec.Discovery != nil {
			field = "spec.discovery"
		}
		stage, ok := s.compileMount(namespace, adminv1.PluginMount{Active: "healthy@builtin"}, mountContext{
			mountID:   poolPrefix + "-filter",
			scope:     scope,
			stage:     "Filter",
			category:  "l2",
			resource:  resource,
			field:     field,
			namespace: namespace,
		})
		if ok {
			s.plan.Stages = append(s.plan.Stages, stage)
		}
		return
	}
	stages := []struct {
		name   string
		field  string
		mounts []adminv1.PluginMount
	}{
		{name: "Filter", field: "filter", mounts: pool.Spec.L2Pipeline.Filter},
		{name: "Score", field: "score", mounts: pool.Spec.L2Pipeline.Score},
		{name: "Pick", field: "pick", mounts: pool.Spec.L2Pipeline.Pick},
		{name: "PostSchedule", field: "postSchedule", mounts: pool.Spec.L2Pipeline.PostSchedule},
	}
	for _, stage := range stages {
		if (stage.name == "Pick") && len(stage.mounts) > 1 {
			s.addIssue(IssueStageConflict, resource, "spec.l2Pipeline.pick", "only one final picker is allowed")
		}
		for i, mount := range stage.mounts {
			binding := PipelineScope(namespace, s.plan.ReleaseGroup, pool.Meta.Name, "", stage.name, i, mount)
			compiled, ok := s.compileMount(namespace, mount, mountContext{
				mountID: binding.MountID, scope: binding.Resource,
				stage:     stage.name,
				category:  "l2",
				resource:  resource,
				field:     fmt.Sprintf("spec.l2Pipeline.%s[%d]", stage.field, i),
				namespace: namespace,
			})
			if ok {
				s.plan.Stages = append(s.plan.Stages, compiled)
			}
		}
	}
}

func (s *compileState) compileEntryAuxiliaryMount(
	namespace string,
	mount adminv1.PluginMount,
	resource, field, id, category string,
	stages []string,
	scope string,
) {
	resolved, ok := s.resolvePlugin(namespace, mount.Active)
	if !ok {
		s.addIssue(
			IssuePluginVersionUnavailable,
			resource,
			field,
			fmt.Sprintf("plugin %q is not selected", mount.Active),
		)
		return
	}
	for _, stage := range stages {
		if !stageSupported(resolved.stages, stage) {
			continue
		}
		compiled, compiledOK := s.compileMount(namespace, mount, mountContext{
			mountID: id, scope: scope, stage: stage, category: category,
			resource: resource, field: field, namespace: namespace,
		})
		if compiledOK {
			s.plan.Stages = append(s.plan.Stages, compiled)
		}
		return
	}
	s.addIssue(
		IssueInvalidDeclaration,
		resource,
		field,
		fmt.Sprintf("plugin %q supports none of stages %v", mount.Active, stages),
	)
}

type mountContext struct {
	mountID      string
	scope        string
	stage        string
	category     string
	resource     string
	field        string
	namespace    string
	allowedPools []string
}

type resolvedPlugin struct {
	name             string
	version          string
	category         string
	carrier          string
	implementationID string
	stages           []string
	planCapability   string
	requiredCaps     []string
	declaration      *adminv1.PluginVersion
	executionState   string
	note             string
}

func (s *compileState) compileMount(
	namespace string,
	mount adminv1.PluginMount,
	where mountContext,
) (planv1.Stage, bool) {
	// Direct compiler users can supply raw configs without going through Admin.
	if len(mount.Config) > 0 {
		if err := configjson.Validate(mount.Config); err != nil {
			s.addIssue(IssueInvalidDeclaration, where.resource, where.field+".config", err.Error())
			return planv1.Stage{}, false
		}
	}
	if mount.Active == "" {
		s.addIssue(IssuePluginVersionUnavailable, where.resource, where.field, "plugin reference is required")
		return planv1.Stage{}, false
	}
	resolved, ok := s.resolvePlugin(namespace, mount.Active)
	if !ok {
		s.addIssue(
			IssuePluginVersionUnavailable,
			where.resource,
			where.field,
			fmt.Sprintf("plugin %q is not selected", mount.Active),
		)
		return planv1.Stage{}, false
	}
	if resolved.category != where.category {
		s.addIssue(
			IssueInvalidDeclaration,
			where.resource,
			where.field,
			fmt.Sprintf("plugin category %q cannot be mounted as %q", resolved.category, where.category),
		)
		return planv1.Stage{}, false
	}
	if !stageSupported(resolved.stages, where.stage) {
		s.addIssue(
			IssueInvalidDeclaration,
			where.resource,
			where.field,
			fmt.Sprintf("plugin %q does not support stage %s", mount.Active, where.stage),
		)
		return planv1.Stage{}, false
	}
	if !s.validateExplicitRestrictions(resolved, mount, where) {
		return planv1.Stage{}, false
	}
	if !plugin.CarrierSupportsStage(
		plugin.Runtime(resolved.carrier),
		plugin.Category(resolved.category),
		where.stage,
	) {
		s.addIssue(
			IssueInvalidDeclaration,
			where.resource,
			where.field,
			fmt.Sprintf("carrier %q cannot run %s at stage %s", resolved.carrier, resolved.category, where.stage),
		)
		return planv1.Stage{}, false
	}
	if mount.Carrier != "" && mount.Carrier != resolved.carrier {
		s.addIssue(
			IssueInvalidDeclaration,
			where.resource,
			where.field+".carrier",
			fmt.Sprintf("declared carrier %q does not match plugin carrier %q", mount.Carrier, resolved.carrier),
		)
		return planv1.Stage{}, false
	}
	pinned := planv1.PinnedPluginVersion{
		Namespace:        namespace,
		Name:             resolved.name,
		Version:          resolved.version,
		ImplementationID: resolved.implementationID,
	}
	if !s.requireMountCapabilities(resolved, mount, where) {
		return planv1.Stage{}, false
	}
	if resolved.declaration != nil {
		s.selectDeclaration(resolved.declaration.Meta, "PluginVersion", resolved.declaration.Meta.Name+"@"+resolved.version)
	}
	if !s.validatePublishableMount(resolved, mount, where) {
		return planv1.Stage{}, false
	}
	config := cloneRaw(mount.Config)
	if (mount.Active == "gemini@builtin" || mount.Active == "rerank@builtin" || mount.Active == "openai-responses@builtin" || mount.Active == "openai-embeddings@builtin" || mount.Active == "anthropic-messages@builtin") && len(config) > 0 {
		var fields map[string]json.RawMessage
		if json.Unmarshal(config, &fields) != nil || len(fields) != 0 {
			s.addIssue(IssueUnpublishableCapability, where.resource, where.field+".config", "inline protocol requires default configuration")
			return planv1.Stage{}, false
		}
	}
	scoreWeight := 1.0
	optional := resolved.carrier == string(plugin.RuntimeBuiltin) && (resolved.name == "prefix-cache" || resolved.name == "engine-load" || resolved.name == "session-sticky")
	if where.stage == "Score" {
		var err error
		scoreWeight, optional, config, err = scoreOptions(config, optional)
		if err != nil {
			s.addIssue(IssueInvalidDeclaration, where.resource, where.field+".config", err.Error())
			return planv1.Stage{}, false
		}
	}
	if mount.Active == "session-sticky@builtin" {
		var cfg struct {
			Header string `json:"sessionHeader"`
		}
		if json.Unmarshal(config, &cfg) != nil || !strings.EqualFold(cfg.Header, "X-InferBraid-Session") {
			s.addIssue(IssueInvalidDeclaration, where.resource, where.field+".config", "only X-InferBraid-Session can opt into session affinity")
			return planv1.Stage{}, false
		}
	}
	if where.stage == "Pick" && resolved.carrier == string(plugin.RuntimeBuiltin) && resolved.name == "pick" {
		if err := validatePickConfig(config); err != nil {
			s.addIssue(IssueInvalidDeclaration, where.resource, where.field+".config", err.Error())
			return planv1.Stage{}, false
		}
	}
	if resolved.carrier != string(plugin.RuntimeBuiltin) {
		if factory, ok := s.registry.Get(mount.Active); ok {
			if approved, ok := factory.(registry.ApprovalProvider); ok {
				scope := registry.MountScope{Resource: where.scope, MountID: where.mountID, Namespace: where.namespace, ReleaseGroup: s.plan.ReleaseGroup, Stage: where.stage}
				if !approved.ApprovesConfig(scope, config) {
					s.addIssue(IssueInvalidDeclaration, where.resource, where.field+".config", "plugin configuration is not approved")
					return planv1.Stage{}, false
				}
				pinned.ImplementationID = approved.PlanIdentity()
			}
		}
		if err := s.registry.ValidateConfig(mount.Active, config); err != nil {
			s.addIssue(IssueInvalidDeclaration, where.resource, where.field+".config", err.Error())
			return planv1.Stage{}, false
		}
	}
	s.pinned[pluginKey(namespace, pinned.Name, pinned.Version)] = pinned
	failurePolicy, ok := s.validateMountGovernance(resolved, mount, where, optional)
	if !ok {
		return planv1.Stage{}, false
	}
	if resolved.planCapability != "" {
		s.required[resolved.planCapability] = capabilities.PlanVersion1
	}
	return planv1.Stage{
		MountID:               where.mountID,
		Scope:                 where.scope,
		Namespace:             where.namespace,
		Category:              where.category,
		Stage:                 where.stage,
		PluginName:            resolved.name,
		PluginVersion:         resolved.version,
		Carrier:               resolved.carrier,
		PluginContractVersion: PluginContractVersion,
		FailurePolicy:         failurePolicy,
		TimeoutMillis:         mount.TimeoutMillis,
		ScoreWeight:           scoreWeight,
		Optional:              optional,
		AllowedPools:          append([]string(nil), where.allowedPools...),
		Config:                config,
	}, true
}

func (s *compileState) requireMountCapabilities(resolved resolvedPlugin, mount adminv1.PluginMount, where mountContext) bool {
	if resolved.carrier != string(plugin.RuntimeBuiltin) {
		// The live external carrier has a narrower, separate host surface.
		// Other external carriers are not executable in Core.
		if len(resolved.requiredCaps) != 0 &&
			(resolved.carrier != string(plugin.RuntimeGRPC) || capabilities.CheckGRPCPrivileges(resolved.requiredCaps, nil) != nil) {
			s.addIssue(IssueUnsupportedCapability, where.resource, where.field,
				fmt.Sprintf("plugin %q requires unavailable carrier capabilities %q", mount.Active, resolved.requiredCaps))
			return false
		}
		return true
	}

	required := slices.Clone(resolved.requiredCaps)
	if s.registry != nil {
		if factory, ok := s.registry.Get(resolved.name + "@builtin"); ok {
			required = append(required, factory.Manifest().RequiredCapabilities...)
		}
	}
	for _, capability := range required {
		name, version := splitCapability(capability)
		availableVersion, exists := capabilities.Resolve(s.input.HostCapabilities, name, version)
		if !exists {
			s.addIssue(IssueUnsupportedCapability, where.resource, where.field,
				fmt.Sprintf("plugin %q requires unavailable capability %q", mount.Active, capability))
			return false
		}
		s.required[name] = availableVersion
	}
	return true
}

// validateExplicitRestrictions rejects known unwired combinations before the
// generic carrier matrix so the issue points at the exact declaration field.
func (s *compileState) validateExplicitRestrictions(
	resolved resolvedPlugin,
	mount adminv1.PluginMount,
	where mountContext,
) bool {
	governanceWired := resolved.executionState == CapabilityExecutable &&
		(where.category != "auth" || (where.stage != "Verify" && where.stage != "Enrich")) &&
		where.stage != "PostSchedule"
	if mount.FailurePolicy != "" && !governanceWired {
		s.addIssue(IssueUnwiredMount, where.resource, where.field+".failurePolicy",
			"failurePolicy is only available on executable stages")
		return false
	}
	if mount.TimeoutMillis != 0 && !governanceWired {
		s.addIssue(IssueUnwiredMount, where.resource, where.field+".timeoutMillis",
			"timeoutMillis is only available on executable stages")
		return false
	}
	if resolved.name == "jwt" || resolved.name == "forward-auth" {
		s.addIssue(IssueUnpublishableCapability, where.resource, where.field,
			fmt.Sprintf("plugin %q is not publishable until its request-path wiring is verified", resolved.name))
		return false
	}
	if where.category == "auth" && (where.stage == "Verify" || where.stage == "Enrich") {
		s.addIssue(IssueUnwiredMount, where.resource, where.field,
			fmt.Sprintf("auth stage %s has no formal request-path call site", where.stage))
		return false
	}
	if resolved.carrier == "wasm" && where.category == "l1" && where.stage == "Filter" {
		s.addIssue(IssueUnwiredMount, where.resource, where.field+".carrier",
			"WASM L1 Filter is not publishable in this build")
		return false
	}
	if where.stage == "PostSchedule" {
		s.addIssue(IssueUnwiredMount, where.resource, where.field,
			"L2 PostSchedule has no publishable executor in this build")
		return false
	}
	if resolved.declaration != nil {
		version := resolved.declaration.Spec.ConfigSchemaVersion
		if version != "" && version != PluginContractVersion {
			s.addIssue(IssueUnsupportedCapability, where.resource, where.field+".configSchemaVersion",
				fmt.Sprintf("plugin config schema %q is incompatible with %q", version, PluginContractVersion))
			return false
		}
	}
	return true
}

func (s *compileState) validateMountGovernance(
	resolved resolvedPlugin,
	mount adminv1.PluginMount,
	where mountContext,
	optional bool,
) (string, bool) {
	policy := plugin.FailurePolicy(mount.FailurePolicy)
	if policy == "" {
		policy = plugin.FailurePolicyFailClosed
	}
	manifest := plugin.Manifest{
		Name: resolved.name, Version: resolved.version,
		Category: plugin.Category(resolved.category), Runtime: plugin.Runtime(resolved.carrier),
		Stages: append([]string(nil), resolved.stages...),
	}
	if err := plugin.ValidateGovernance(manifest, where.stage, !optional, plugin.MountGovernance{
		FailurePolicy: policy,
		TimeoutMillis: mount.TimeoutMillis,
	}); err != nil {
		field := where.field + ".failurePolicy"
		if mount.TimeoutMillis < 0 || mount.TimeoutMillis > plugin.MaxTimeoutMillis {
			field = where.field + ".timeoutMillis"
		}
		s.addIssue(IssueInvalidDeclaration, where.resource, field, err.Error())
		return "", false
	}
	return string(policy), true
}

// validatePublishableMount rejects factories that are registered or warmed
// but have no verified formal request-path call site.
func (s *compileState) validatePublishableMount(
	resolved resolvedPlugin,
	mount adminv1.PluginMount,
	where mountContext,
) bool {
	if resolved.executionState != CapabilityExecutable {
		s.addIssue(IssueUnpublishableCapability, where.resource, where.field,
			fmt.Sprintf("plugin %q is registered but not publishable at stage %s", mount.Active, where.stage))
		return false
	}
	return true
}

// ScoreConfig returns only the bytes delivered to the scorer and bound by installation approvals.
func ScoreConfig(raw json.RawMessage) (json.RawMessage, error) {
	_, _, config, err := scoreOptions(raw, false)
	return config, err
}

// scoreOptions extracts compiler-owned aggregation metadata from a Score
// mount and strips it from the plugin config. Scorers keep their own schemas.
func scoreOptions(config json.RawMessage, defaultOptional bool) (weight float64, optional bool, cleaned json.RawMessage, err error) {
	if len(config) == 0 {
		return 1, defaultOptional, config, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(config, &fields); err != nil {
		return 0, false, nil, fmt.Errorf("invalid score config: %w", err)
	}
	weight = 1.0
	optional = defaultOptional
	if raw, ok := fields["weight"]; ok {
		if err := json.Unmarshal(raw, &weight); err != nil {
			return 0, false, nil, fmt.Errorf("score weight must be a number: %w", err)
		}
		delete(fields, "weight")
	}
	if raw, ok := fields["optional"]; ok {
		if err := json.Unmarshal(raw, &optional); err != nil {
			return 0, false, nil, fmt.Errorf("score optional must be a boolean: %w", err)
		}
		delete(fields, "optional")
	}
	if weight < 0 || weight > 1 || weight != weight {
		return 0, false, nil, fmt.Errorf("score weight must be within [0,1]")
	}
	cleaned = json.RawMessage(nil)
	if len(fields) != 0 {
		encoded, err := json.Marshal(fields)
		if err != nil {
			return 0, false, nil, err
		}
		cleaned = encoded
	}
	return weight, optional, cleaned, nil
}

func validatePickConfig(config json.RawMessage) error {
	if len(config) == 0 {
		return nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(config, &fields); err != nil {
		return fmt.Errorf("invalid pick config: %w", err)
	}
	if _, ok := fields["scores"]; ok {
		return fmt.Errorf("static pick scores are not publishable; use L2 Score stages")
	}
	return nil
}

func (s *compileState) resolvePlugin(namespace, active string) (resolvedPlugin, bool) {
	name, version, ok := splitPluginRef(active)
	if !ok {
		return resolvedPlugin{}, false
	}
	if version == "builtin" {
		builtin, exists := builtinPlugins[name]
		if !exists {
			return resolvedPlugin{}, false
		}
		return builtin, true
	}
	declaration, exists := s.plugins[pluginKey(namespace, name, version)]
	if !exists {
		return resolvedPlugin{}, false
	}
	// A stored PluginVersion is executable only when it names an executable
	// builtin, uses the builtin carrier, and declares a subset of that
	// builtin's stages. carrier=builtin and labels.publishable do not widen
	// the compiler whitelist.
	state := CapabilityPreheatable
	note := "declared plugin versions stay preheatable unless they match an executable builtin"
	var planCapability string
	if builtin, ok := executableBuiltinDeclaration(name, declaration.Spec); ok {
		state = CapabilityExecutable
		note = "declared builtin is limited to the compiler whitelist"
		planCapability = builtin.planCapability
	} else if s.executableExternalDeclaration(active, declaration.Spec) {
		state = CapabilityExecutable
		note = "external plugin matches a local gateway registration"
	}
	return resolvedPlugin{
		name:             name,
		version:          version,
		category:         declaration.Spec.Category,
		carrier:          declaration.Spec.Carrier,
		implementationID: declaration.Spec.ImplementationID,
		stages:           append([]string(nil), declaration.Spec.Stages...),
		planCapability:   planCapability,
		requiredCaps:     append([]string(nil), declaration.Spec.RequiredCapabilities...),
		declaration:      &declaration,
		executionState:   state,
		note:             note,
	}, true
}

func (s *compileState) executableExternalDeclaration(key string, spec adminv1.PluginVersionSpec) bool {
	if s.registry == nil {
		return false
	}
	factory, ok := s.registry.Get(key)
	if !ok {
		return false
	}
	manifest := factory.Manifest()
	return capabilities.ExternalManifest(manifest) &&
		spec.Carrier == string(manifest.Runtime) && spec.Category == string(manifest.Category) &&
		spec.ImplementationID == manifest.ImplementationID &&
		(spec.CarrierProtocol == "" || spec.CarrierProtocol == manifest.CarrierVersion) &&
		capabilities.CheckGRPCPrivileges(spec.RequiredCapabilities, spec.Permissions) == nil &&
		stagesAreSubset(spec.Stages, manifest.Stages)
}

func executableBuiltinDeclaration(name string, spec adminv1.PluginVersionSpec) (resolvedPlugin, bool) {
	if spec.Carrier != string(plugin.RuntimeBuiltin) {
		return resolvedPlugin{}, false
	}
	builtin, ok := builtinPlugins[name]
	if !ok || builtin.executionState != CapabilityExecutable {
		return resolvedPlugin{}, false
	}
	if spec.Category != "" && spec.Category != builtin.category {
		return resolvedPlugin{}, false
	}
	if !stagesAreSubset(spec.Stages, builtin.stages) {
		return resolvedPlugin{}, false
	}
	return builtin, true
}

func stagesAreSubset(declared, allowed []string) bool {
	if len(declared) == 0 {
		return false
	}
	allowedSet := make(map[string]struct{}, len(allowed))
	for _, stage := range allowed {
		allowedSet[stage] = struct{}{}
	}
	for _, stage := range declared {
		if _, ok := allowedSet[stage]; !ok {
			return false
		}
	}
	return true
}

func (s *compileState) validateRoutePoolCapabilities(
	resource string,
	spec adminv1.ModelRouteSpec,
	pool adminv1.BackendPool,
) {
	if operation := pool.Spec.Capabilities["operation"]; operation != "" &&
		spec.OperationID != "" && operation != spec.OperationID {
		s.addIssue(
			IssueUnsupportedCapability,
			resource,
			"spec.operationId",
			fmt.Sprintf("pool %q supports operation %q, not %q", pool.Meta.Name, operation, spec.OperationID),
		)
	}
	for _, capability := range spec.RequiredCapabilities {
		value, exists := pool.Spec.Capabilities[capability]
		if !exists || value == "false" {
			s.addIssue(
				IssueUnsupportedCapability,
				resource,
				"spec.requiredCapabilities",
				fmt.Sprintf("pool %q lacks required capability %q", pool.Meta.Name, capability),
			)
		}
	}
}

func (s *compileState) validateDiscovery(resource string, pool adminv1.BackendPool) {
	spec := pool.Spec.Discovery
	if spec == nil {
		return
	}
	if spec.Scheme != "" {
		scheme := strings.ToLower(strings.TrimSpace(spec.Scheme))
		if scheme != "http" && scheme != "https" {
			s.addIssue(IssueInvalidDeclaration, resource, "spec.discovery.scheme", "discovery scheme must be http or https")
		}
	}
	if spec.AddressMode != "" {
		mode := strings.TrimSpace(spec.AddressMode)
		if mode != "perReplica" && mode != "aggregatedProxy" {
			s.addIssue(IssueInvalidDeclaration, resource, "spec.discovery.addressMode", "unsupported discovery addressMode")
		}
	}
	if spec.Port < 0 || spec.Port > 65535 {
		s.addIssue(IssueInvalidDeclaration, resource, "spec.discovery.port", "discovery port must be between 1 and 65535")
	}
	source := spec.EffectiveSource()
	switch source {
	case "", "static":
	case "selector":
		if len(spec.Selector) == 0 {
			s.addIssue(IssueInvalidDeclaration, resource, "spec.discovery.selector", "selector discovery requires at least one pod label")
		}
		if spec.Port == 0 && strings.TrimSpace(spec.PortName) == "" {
			s.addIssue(IssueInvalidDeclaration, resource, "spec.discovery.port", "selector discovery requires port or portName")
		}
	case "service":
		if strings.TrimSpace(spec.ServiceName) == "" {
			s.addIssue(IssueInvalidDeclaration, resource, "spec.discovery.serviceName", "service discovery requires serviceName")
		}
	default:
		s.addIssue(IssueInvalidDeclaration, resource, "spec.discovery.source", "unsupported discovery source")
	}
}

func (s *compileState) validateEndpoints(resource string, pool adminv1.BackendPool) {
	seen := make(map[string]struct{}, len(pool.Spec.StaticEndpoints))
	for i, endpoint := range pool.Spec.StaticEndpoints {
		if endpoint.ID == "" {
			s.addIssue(IssueInvalidEndpoint, resource, fmt.Sprintf("spec.staticEndpoints[%d].id", i),
				"endpoint ID is required")
		}
		if _, duplicate := seen[endpoint.ID]; duplicate {
			s.addIssue(IssueDuplicateEndpoint, resource, fmt.Sprintf("spec.staticEndpoints[%d].id", i),
				fmt.Sprintf("endpoint ID %q is not unique within the pool", endpoint.ID))
		}
		seen[endpoint.ID] = struct{}{}
		if endpoint.Address == "" {
			s.addIssue(IssueInvalidEndpoint, resource, fmt.Sprintf("spec.staticEndpoints[%d].address", i),
				"endpoint address is required")
			continue
		}
		parsed, err := url.Parse(endpoint.Address)
		if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
			s.addIssue(IssueInvalidEndpoint, resource, fmt.Sprintf("spec.staticEndpoints[%d].address", i),
				"endpoint must be an absolute URL without credentials, query, or fragment")
			continue
		}
		if parsed.Scheme != "http" && parsed.Scheme != "https" {
			s.addIssue(IssueInvalidEndpoint, resource, fmt.Sprintf("spec.staticEndpoints[%d].address", i),
				"self-hosted pools require an absolute HTTP or HTTPS endpoint")
		}
	}
}

func (s *compileState) finishPlan() {
	s.plan.PluginContractVersion = PluginContractVersion
	credentialKeys := make([]string, 0, len(s.usedCreds))
	for key := range s.usedCreds {
		credentialKeys = append(credentialKeys, key)
	}
	sort.Strings(credentialKeys)
	for _, key := range credentialKeys {
		credential := s.credentials[key]
		s.selectDeclaration(credential.Meta, "Credential", credential.Meta.Name)
	}
	for _, plugin := range s.pinned {
		s.plan.PluginVersions = append(s.plan.PluginVersions, plugin)
	}
	for _, credential := range s.pinnedCreds {
		s.plan.CredentialVersions = append(s.plan.CredentialVersions, credential)
	}
	for _, name := range slices.Sorted(maps.Keys(s.required)) {
		version := s.required[name]
		if s.input.HostCapabilities != nil {
			if _, ok := capabilities.Resolve(s.input.HostCapabilities, name, version); !ok {
				s.addIssue(IssueUnsupportedCapability, "release", "requiredCapabilities",
					fmt.Sprintf("Core does not support required plan capability %q (version %q)", name, version))
				continue
			}
		}
		s.plan.RequiredCapabilities = append(s.plan.RequiredCapabilities, planv1.CapabilityRequirement{
			Name: name, Version: version,
		})
	}
}

func (s *compileState) selectDeclaration(meta adminv1.ResourceMeta, kind, name string) {
	s.plan.SelectedDeclarations = append(s.plan.SelectedDeclarations, planv1.ResourceVersion{
		Namespace: defaultString(meta.Namespace, adminv1.DefaultNamespace),
		Kind:      kind,
		Name:      name,
		Revision:  meta.Revision,
	})
}

func (s *compileState) addIssue(code, resource, field, message string) {
	s.issues = append(s.issues, issue(code, resource, field, message))
}

func issue(code, resource, field, message string) adminv1.Issue {
	return adminv1.Issue{Code: code, Resource: resource, FieldPath: field, Message: message}
}

// builtinPlugins is the compile-time publishable set. Every entry must have a
// real request-path call site; factory-only implementations belong in
// catalogOnlyPlugins instead.
var builtinPlugins = map[string]resolvedPlugin{
	"jwt": {
		name: "jwt", version: "builtin-v1", category: "auth", carrier: "builtin",
		implementationID: "builtin/jwt/1", stages: []string{"Authenticate"},
		executionState: CapabilityRegistered,
		note:           "auth extension deferred until PR-12 request-path verification",
	},
	"forward-auth": {
		name: "forward-auth", version: "builtin-v1", category: "auth", carrier: "builtin",
		implementationID: "builtin/forward-auth/1", stages: []string{"Authenticate"},
		executionState: CapabilityRegistered,
		note:           "auth extension deferred until PR-12 request-path verification",
	},
	"api-key": {
		name: "api-key", version: "builtin-v1", category: "auth", carrier: "builtin",
		implementationID: "builtin/api-key/1", stages: []string{plugin.StageAuthenticate},
		executionState: CapabilityExecutable,
		planCapability: capabilities.PluginAuth,
	},
	"healthy": {
		name: "healthy", version: "builtin-v1", category: "l2", carrier: "builtin",
		implementationID: "builtin/healthy/1", stages: []string{"Filter"},
		executionState: CapabilityExecutable,
	},
	"session-sticky": {name: "session-sticky", version: "builtin-v1", category: "l2", carrier: "builtin", implementationID: "builtin/session-sticky/1", stages: []string{"Score"}, executionState: CapabilityExecutable},
	"engine-load":    {name: "engine-load", version: "builtin-v1", category: "l2", carrier: "builtin", implementationID: "builtin/engine-load/1", stages: []string{"Score"}, executionState: CapabilityExecutable},
	"vllm":           {name: "vllm", version: "builtin-v1", category: "metrics_collector", carrier: "builtin", implementationID: "builtin/vllm/1", stages: []string{"CollectSignals"}, executionState: CapabilityExecutable},
	"sglang":         {name: "sglang", version: "builtin-v1", category: "metrics_collector", carrier: "builtin", implementationID: "builtin/sglang/1", stages: []string{"CollectSignals"}, executionState: CapabilityExecutable},
	"least-request": {
		name: "least-request", version: "builtin-v1", category: "l2", carrier: "builtin",
		implementationID: "builtin/least-request/1", stages: []string{"Filter", "Score"},
		executionState: CapabilityExecutable,
	},
	"prefix-cache": {
		name: "prefix-cache", version: "builtin-v1", category: "l2", carrier: "builtin",
		implementationID: "builtin/prefix-cache/1", stages: []string{"Score"},
		executionState: CapabilityExecutable,
		note:           "approximate endpoint-level preference; not exact KV routing",
	},
	"pick": {
		name: "pick", version: "builtin-v1", category: "l2", carrier: "builtin",
		implementationID: "builtin/pick/1", stages: []string{"Pick"},
		executionState: CapabilityExecutable,
		note:           "uses scores aggregated by the host from L2 Score stages",
	},
	"openai-responses": {
		name: "openai-responses", version: "builtin-v1", category: "protocol", carrier: "builtin",
		implementationID: "builtin/openai-responses/1", stages: []string{plugin.StageDecode, plugin.StageEncodeUpstream},
		executionState: CapabilityExecutable, planCapability: capabilities.Responses,
	},
	"rerank": {
		name: "rerank", version: "builtin-v1", category: "protocol", carrier: "builtin",
		implementationID: "builtin/rerank/1", stages: []string{plugin.StageDecode, plugin.StageEncodeUpstream},
		executionState: CapabilityExecutable, planCapability: capabilities.Rerank,
	},
	"gemini": {
		name: "gemini", version: "builtin-v1", category: "protocol", carrier: "builtin",
		implementationID: "builtin/gemini/1", stages: []string{plugin.StageDecode, plugin.StageEncodeUpstream},
		executionState: CapabilityExecutable, planCapability: capabilities.Gemini,
	},
	"anthropic-messages": {
		name: "anthropic-messages", version: "builtin-v1", category: "protocol", carrier: "builtin",
		implementationID: "builtin/anthropic-messages/1", stages: []string{plugin.StageDecode, plugin.StageEncodeUpstream},
		executionState: CapabilityExecutable, planCapability: capabilities.Messages,
	},
	"openai-embeddings": {
		name: "openai-embeddings", version: "builtin-v1", category: "protocol", carrier: "builtin",
		implementationID: "builtin/openai-embeddings/1", stages: []string{plugin.StageDecode, plugin.StageEncodeUpstream},
		executionState: CapabilityExecutable, planCapability: capabilities.Embeddings,
	},
	"openai-chat": {
		name: "openai-chat", version: "builtin-v1", category: "protocol", carrier: "builtin",
		implementationID: "builtin/openai-chat/1", stages: []string{plugin.StageDecode, plugin.StageEncodeUpstream},
		executionState: CapabilityExecutable,
		planCapability: capabilities.Chat,
	},
	"passthrough": {
		name: "passthrough", version: "builtin-v1", category: "protocol", carrier: "builtin",
		implementationID: "builtin/passthrough/1", stages: []string{"Decode", "EncodeUpstream"},
		executionState: CapabilityExecutable,
	},
	"logobs": {
		name: "logobs", version: "builtin-v1", category: "observer", carrier: "builtin",
		implementationID: "builtin/logobs/1", stages: []string{"ConsumeEvents"},
		executionState: CapabilityExecutable,
	},
	"access-log": {
		name: "access-log", version: "builtin-v1", category: "observer", carrier: "builtin",
		implementationID: "builtin/access-log/1", stages: []string{"ConsumeEvents"},
		executionState: CapabilityExecutable,
	},
	"prometheus": {
		name: "prometheus", version: "builtin-v1", category: "observer", carrier: "builtin",
		implementationID: "builtin/prometheus/1", stages: []string{"ConsumeEvents"},
		executionState: CapabilityExecutable,
	},
	"weighted": {
		name: "weighted", version: "builtin-v1", category: "l1", carrier: "builtin",
		implementationID: "builtin/weighted/1", stages: []string{"Select"},
		executionState: CapabilityExecutable,
	},
	"failover": {
		name: "failover", version: "builtin-v1", category: "l1", carrier: "builtin",
		implementationID: "builtin/failover/1", stages: []string{"Failover"},
		executionState: CapabilityExecutable,
	},
}

// catalogOnlyPlugins are registered or warmed by the host but have no verified
// formal request-path call site in this build. They are visible for auditing
// and must not be offered as publishable Dashboard presets.
var catalogOnlyPlugins = []CapabilityEntry{
	{Name: "least-latency", Version: "builtin", Category: "l2", Carrier: "builtin", Stages: []string{"Score"}, State: CapabilityRegistered},
	{Name: "gpu-usage", Version: "builtin", Category: "l2", Carrier: "builtin", Stages: []string{"Score"}, State: CapabilityRegistered,
		Note: "current signal is GPU cache occupancy, not compute utilization"},
	{Name: "header-match", Version: "builtin", Category: "l1", Carrier: "builtin", Stages: []string{"Match"}, State: CapabilityPreheatable},
	{Name: "quota", Version: "builtin", Category: "l1", Carrier: "builtin", Stages: []string{"RequestAdmit"}, State: CapabilityPreheatable},
	{Name: "telemetry", Version: "builtin", Category: "observer", Carrier: "builtin", Stages: []string{"ConsumeEvents"}, State: CapabilityRegistered,
		Note: "host-managed built-in request telemetry sink; enable with --enable-telemetry instead of Entry mounts"},
}

var catalogRestrictions = []CapabilityRestriction{
	{Name: "jwt", Field: "spec.primaryAuth", Reason: "JWT authentication is not wired into the formal request path"},
	{Name: "forward-auth", Field: "spec.primaryAuth", Reason: "forward authentication is not wired into the formal request path"},
	{Carrier: "wasm", Category: "l1", Stage: "Filter", Reason: "WASM L1 Filter carrier signature and host candidate recheck are not wired"},
	{Category: "auth", Stage: "Verify", Reason: "Auth Verify is not wired into the formal request path"},
	{Category: "auth", Stage: "Enrich", Reason: "Auth Enrich is not wired into the formal request path"},
	{Stage: "PostSchedule", Field: "spec.l2Pipeline.postSchedule", Reason: "no publishable L2 PostSchedule executor is wired in this build"},
}

func sortedBuiltinNames() []string {
	names := make([]string, 0, len(builtinPlugins))
	for name := range builtinPlugins {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func activeCredentialVersion(credential adminv1.Credential) (string, bool) {
	for _, version := range credential.Versions {
		if version.Version != "" && (version.Status == "" || version.Status == "active" || version.Status == "ready") {
			return version.Version, true
		}
	}
	return "", false
}

func allTargetsSupport(
	targets []planv1.PoolTarget,
	pools map[string]adminv1.BackendPool,
	namespace, capability string,
) bool {
	if len(targets) == 0 {
		return false
	}
	for _, target := range targets {
		pool, ok := pools[resourceKey(namespace, target.PoolID)]
		if !ok || pool.Spec.Capabilities[capability] != "true" {
			return false
		}
	}
	return true
}

func localReference(namespace, reference string) (string, bool) {
	if reference == "" {
		return "", true
	}
	parts := strings.Split(reference, "/")
	if len(parts) == 1 {
		return parts[0], true
	}
	if len(parts) == 2 && parts[0] == namespace && parts[1] != "" {
		return parts[1], true
	}
	return "", false
}

func splitPluginRef(reference string) (name, version string, ok bool) {
	at := strings.LastIndex(reference, "@")
	if at <= 0 || at == len(reference)-1 || strings.Contains(reference[:at], "/") {
		return "", "", false
	}
	return reference[:at], reference[at+1:], true
}

func splitCapability(value string) (name, version string) {
	parts := strings.SplitN(value, "@", 2)
	if len(parts) == 2 {
		return parts[0], parts[1]
	}
	return value, ""
}

func stageSupported(stages []string, stage string) bool {
	for _, candidate := range stages {
		if strings.EqualFold(candidate, stage) {
			return true
		}
		if stage == "EncodeUpstream" && strings.EqualFold(candidate, "Encode") {
			return true
		}
	}
	return false
}

func validMatchMode(mode string) bool {
	return mode == "by_model" || mode == "by_path" || mode == "passthrough"
}

func normalizePath(value string) string {
	if value == "" {
		return "/"
	}
	cleaned := path.Clean("/" + strings.TrimSpace(value))
	if cleaned == "." {
		return "/"
	}
	return cleaned
}

func scopedResource(namespace, value string) string {
	if defaultString(namespace, adminv1.DefaultNamespace) == adminv1.DefaultNamespace {
		return value
	}
	return namespace + "/" + value
}

func scopedName(namespace, value string) string {
	if defaultString(namespace, adminv1.DefaultNamespace) == adminv1.DefaultNamespace {
		return value
	}
	return namespace + "-" + value
}

func mustJSON(value any) json.RawMessage {
	raw, err := json.Marshal(value)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return raw
}

func sameWeights(config json.RawMessage, weights map[string]int64) bool {
	if len(config) == 0 {
		return false
	}
	var parsed struct {
		Weights map[string]int64 `json:"weights"`
	}
	if err := json.Unmarshal(config, &parsed); err != nil || len(parsed.Weights) != len(weights) {
		return false
	}
	for name, weight := range weights {
		if parsed.Weights[name] != weight {
			return false
		}
	}
	return true
}

func resourceKey(namespace, name string) string {
	return defaultString(namespace, adminv1.DefaultNamespace) + "\x00" + name
}

func pluginKey(namespace, name, version string) string {
	return resourceKey(namespace, name) + "\x00" + version
}

func resourceName(kind, namespace, name string) string {
	return kind + "/" + defaultString(namespace, adminv1.DefaultNamespace) + "/" + name
}

func defaultString(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func mountID(mount adminv1.PluginMount, fallback string, index int) string {
	if mount.MountID != "" {
		return mount.MountID
	}
	if index == 0 {
		return fallback
	}
	return fmt.Sprintf("%s-%d", fallback, index+1)
}

func cloneMap(input map[string]string) map[string]string {
	out := make(map[string]string, len(input))
	maps.Copy(out, input)
	return out
}

func cloneRaw(input json.RawMessage) json.RawMessage {
	return append(json.RawMessage(nil), input...)
}

func contains(values []string, value string) bool {
	return slices.Contains(values, value)
}

// PipelineScope derives the same resource and mount identity used for L1/L2 compilation.
func PipelineScope(namespace, group, name, entry, stage string, index int, mount adminv1.PluginMount) registry.MountScope {
	resource, prefix := "pool/"+name, name
	if entry != "" {
		resource, prefix = "route/"+entry+"/"+name, "route-"+name
	}
	fallback := scopedName(namespace, prefix) + "-" + strings.ToLower(stage)
	id := mountID(mount, fallback, index)
	if stage == "Select" {
		id = fallback
	}
	return registry.MountScope{Namespace: namespace, ReleaseGroup: group, Resource: scopedResource(namespace, resource), MountID: id, Stage: stage}
}
