// Package compiler validates Admin declarations and produces immutable plans.
package compiler

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"sort"
	"strings"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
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
)

// Input is a consistent set of immutable declaration versions selected for a
// candidate release. Compile only follows dependencies inside this set.
type Input struct {
	ReleaseGroup string
	Revision     string
	Entries      []adminv1.Entry
	Routes       []adminv1.ModelRoute
	Pools        []adminv1.BackendPool
	Plugins      []adminv1.PluginVersion
	Credentials  []adminv1.Credential
	// HostCapabilities are the capabilities available to prepare the plan.
	// Plugin-required capabilities not present here reject compilation.
	HostCapabilities map[string]string
}

// Compiler compiles selected declaration versions. It has no mutable state and
// can be reused concurrently.
type Compiler struct{}

// New constructs a declaration compiler.
func New() *Compiler { return &Compiler{} }

// Compile validates the dependency closure and returns a digested plan.
// Validation failures are returned as structured issues and never as a partial
// executable plan.
func (c *Compiler) Compile(ctx context.Context, in Input) (planv1.Plan, []adminv1.Issue) {
	if err := ctx.Err(); err != nil {
		return planv1.Plan{}, []adminv1.Issue{issue(IssueInvalidDeclaration, "", "", err.Error())}
	}
	state := compileState{
		input:       in,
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
			mountID:  "entry-" + entry.Meta.Name + "-protocol",
			scope:    "entry/" + entry.Meta.Name,
			stage:    "Decode",
			category: "protocol",
			resource: resource,
			field:    "spec.protocol",
		})
		if ok {
			s.plan.Stages = append(s.plan.Stages, protocol)
		}
		authMountID := ""
		if entry.Spec.PrimaryAuth != nil {
			auth, authOK := s.compileMount(ns, *entry.Spec.PrimaryAuth, mountContext{
				mountID:  "entry-" + entry.Meta.Name + "-auth",
				scope:    "entry/" + entry.Meta.Name,
				stage:    "Authenticate",
				category: "auth",
				resource: resource,
				field:    "spec.primaryAuth",
			})
			if authOK {
				authMountID = auth.MountID
				s.plan.Stages = append(s.plan.Stages, auth)
				s.required["plugin.auth"] = "1"
			}
		}
		for i, mount := range entry.Spec.AuthPipeline {
			s.compileEntryAuxiliaryMount(
				ns,
				mount,
				resource,
				fmt.Sprintf("spec.authPipeline[%d]", i),
				mountID(mount, "entry-"+entry.Meta.Name+"-auth-pipeline", i),
				"auth",
				[]string{"Verify", "Enrich"},
				"entry/"+entry.Meta.Name,
			)
		}
		for i, mount := range entry.Spec.ObserverPlugins {
			s.compileEntryAuxiliaryMount(
				ns,
				mount,
				resource,
				fmt.Sprintf("spec.observerPlugins[%d]", i),
				mountID(mount, "entry-"+entry.Meta.Name+"-observer", i),
				"observer",
				[]string{"ConsumeEvents"},
				"entry/"+entry.Meta.Name,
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
		weights := make(map[string]int32, len(route.Spec.Targets))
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
			s.validateRoutePoolCapabilities(resource, route.Spec, pool)
			s.usedPools[resourceKey(ns, poolName)] = struct{}{}
			targets = append(targets, planv1.PoolTarget{PoolID: poolName, Weight: target.Weight})
			weights[poolName] = target.Weight
		}

		s.compileRoutePipeline(ns, entryID, routeKey, resource, route.Spec)
		if len(route.Spec.L1Pipeline.Select) != 0 && len(route.Spec.Targets) != 0 {
			s.addIssue(
				IssueStageConflict,
				resource,
				"spec.l1Pipeline.select",
				"target weights and an explicit Select stage cannot both declare selection",
			)
		} else if len(route.Spec.Targets) != 0 {
			config, _ := json.Marshal(map[string]any{"weights": weights})
			stage, ok := s.compileMount(ns, adminv1.PluginMount{
				Active: "weighted@builtin",
				Config: config,
			}, mountContext{
				mountID:  "route-" + routeKey + "-select",
				scope:    "route/" + entryID + "/" + routeKey,
				stage:    "Select",
				category: "l1",
				resource: resource,
				field:    "spec.targets",
			})
			if ok {
				s.plan.Stages = append(s.plan.Stages, stage)
			}
		}

		required := append([]string(nil), route.Spec.RequiredCapabilities...)
		if route.Spec.OperationID == "openai.chat" && !contains(required, "chat.v1") {
			required = append(required, "chat.v1")
		}
		if allTargetsSupport(targets, s.pools, ns, "streaming") && !contains(required, "streaming") {
			required = append(required, "streaming")
		}
		sort.Strings(required)
		s.plan.AuthorizedRoutes = append(s.plan.AuthorizedRoutes, planv1.AuthorizedRoute{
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
	scope := "route/" + entryID + "/" + routeKey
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
			compiled, ok := s.compileMount(namespace, mount, mountContext{
				mountID:  mountID(mount, "route-"+routeKey+"-"+strings.ToLower(stage.name), i),
				scope:    scope,
				stage:    stage.name,
				category: "l1",
				resource: resource,
				field:    fmt.Sprintf("spec.%s[%d]", stage.field, i),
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
		if pool.Spec.Kind != "self_hosted" && pool.Spec.Kind != "external" {
			s.addIssue(IssueUnsupportedPoolKind, resource, "spec.kind", "pool kind must be self_hosted or external")
		}
		if pool.Spec.Kind == "external" && len(pool.Spec.L2Pipeline.Filter)+len(pool.Spec.L2Pipeline.Score)+len(pool.Spec.L2Pipeline.Pick) != 0 {
			s.addIssue(IssueStageConflict, resource, "spec.l2Pipeline", "external pools cannot configure L2 stages")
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
			mountID:  pool.Meta.Name + "-protocol",
			scope:    "pool/" + pool.Meta.Name,
			stage:    "EncodeUpstream",
			category: "protocol",
			resource: resource,
			field:    "spec.protocol",
		})
		if pool.Spec.Kind == "self_hosted" {
			s.compilePoolPipeline(ns, resource, pool)
		}
		for i, mount := range pool.Spec.MetricsCollectors {
			s.compileEntryAuxiliaryMount(
				ns,
				mount,
				resource,
				fmt.Sprintf("spec.metricsCollectors[%d]", i),
				mountID(mount, pool.Meta.Name+"-metrics", i),
				"metrics_collector",
				[]string{"CollectSignals"},
				"pool/"+pool.Meta.Name,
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
			bindingID = pool.Spec.Discovery.BindingID
			if bindingID == "" {
				bindingID = pool.Meta.UID + "@" + pool.Spec.Discovery.DefinitionRevision
			}
			s.plan.DiscoveryBindings = append(s.plan.DiscoveryBindings, planv1.DiscoveryBinding{
				PoolUID: pool.Meta.UID, BindingID: bindingID,
			})
		}
		if len(staticEndpoints) != 0 {
			s.required["static-endpoints"] = "1"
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
	scope := "pool/" + pool.Meta.Name
	hasExplicit := len(pool.Spec.L2Pipeline.Filter) != 0 ||
		len(pool.Spec.L2Pipeline.Score) != 0 ||
		len(pool.Spec.L2Pipeline.Pick) != 0 ||
		len(pool.Spec.L2Pipeline.PostSchedule) != 0
	if !hasExplicit && len(pool.Spec.StaticEndpoints) > 1 {
		stage, ok := s.compileMount(namespace, adminv1.PluginMount{Active: "healthy@builtin"}, mountContext{
			mountID:  pool.Meta.Name + "-filter",
			scope:    scope,
			stage:    "Filter",
			category: "l2",
			resource: resource,
			field:    "spec.staticEndpoints",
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
			compiled, ok := s.compileMount(namespace, mount, mountContext{
				mountID:  mountID(mount, pool.Meta.Name+"-"+strings.ToLower(stage.name), i),
				scope:    scope,
				stage:    stage.name,
				category: "l2",
				resource: resource,
				field:    fmt.Sprintf("spec.l2Pipeline.%s[%d]", stage.field, i),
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
			resource: resource, field: field,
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
	mountID  string
	scope    string
	stage    string
	category string
	resource string
	field    string
}

type resolvedPlugin struct {
	name             string
	version          string
	category         string
	carrier          string
	implementationID string
	stages           []string
	requiredCaps     []string
	declaration      *adminv1.PluginVersion
}

func (s *compileState) compileMount(
	namespace string,
	mount adminv1.PluginMount,
	where mountContext,
) (planv1.Stage, bool) {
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
	s.pinned[pluginKey(namespace, pinned.Name, pinned.Version)] = pinned
	for _, capability := range resolved.requiredCaps {
		name, version := splitCapability(capability)
		availableVersion, exists := s.input.HostCapabilities[name]
		if !exists {
			availableVersion, exists = s.input.HostCapabilities[capability]
		}
		if !exists || (version != "" && availableVersion != "" && availableVersion != version) {
			s.addIssue(
				IssueUnsupportedCapability,
				where.resource,
				where.field,
				fmt.Sprintf("plugin %q requires unavailable capability %q", mount.Active, capability),
			)
			return planv1.Stage{}, false
		}
		s.required[name] = version
	}
	if resolved.declaration != nil {
		s.selectDeclaration(resolved.declaration.Meta, "PluginVersion", resolved.declaration.Meta.Name+"@"+resolved.version)
	}
	return planv1.Stage{
		MountID:       where.mountID,
		Scope:         where.scope,
		Category:      where.category,
		Stage:         where.stage,
		PluginName:    resolved.name,
		PluginVersion: resolved.version,
		Carrier:       resolved.carrier,
		Config:        cloneRaw(mount.Config),
	}, true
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
	return resolvedPlugin{
		name:             name,
		version:          version,
		category:         declaration.Spec.Category,
		carrier:          declaration.Spec.Carrier,
		implementationID: declaration.Spec.ImplementationID,
		stages:           append([]string(nil), declaration.Spec.Stages...),
		requiredCaps:     append([]string(nil), declaration.Spec.RequiredCapabilities...),
		declaration:      &declaration,
	}, true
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

func (s *compileState) finishPlan() {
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
	if containsPlugin(s.plan.PluginVersions, "openai-chat") {
		s.required["chat.v1"] = "1"
	}
	for name, version := range s.required {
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

var builtinPlugins = map[string]resolvedPlugin{
	"api-key": {
		name: "api-key", version: "builtin-v1", category: "auth", carrier: "builtin",
		implementationID: "builtin/api-key/1", stages: []string{"Authenticate"},
	},
	"healthy": {
		name: "healthy", version: "builtin-v1", category: "l2", carrier: "builtin",
		implementationID: "builtin/healthy/1", stages: []string{"Filter"},
	},
	"openai-chat": {
		name: "openai-chat", version: "builtin-v1", category: "protocol", carrier: "builtin",
		implementationID: "builtin/openai-chat/1", stages: []string{"Decode", "EncodeUpstream"},
	},
	"passthrough": {
		name: "passthrough", version: "builtin-v1", category: "protocol", carrier: "builtin",
		implementationID: "builtin/passthrough/1", stages: []string{"Decode", "EncodeUpstream"},
	},
	"logobs": {
		name: "logobs", version: "builtin-v1", category: "observer", carrier: "builtin",
		implementationID: "builtin/logobs/1", stages: []string{"ConsumeEvents"},
	},
	"weighted": {
		name: "weighted", version: "builtin-v1", category: "l1", carrier: "builtin",
		implementationID: "builtin/weighted/1", stages: []string{"Select"},
	},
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

func containsPlugin(values []planv1.PinnedPluginVersion, name string) bool {
	for _, value := range values {
		if value.Name == name {
			return true
		}
	}
	return false
}
