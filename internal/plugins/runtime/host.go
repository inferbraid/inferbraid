// Package runtime provides the in-process plugin host used by the data plane.
package runtime

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/inferbraid/inferbraid/internal/dataplane/attribution"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Fallback names the only request-path degradation supported by this host.
// Skip must be declared at release preparation time; an omitted fallback is
// fail-closed.
type Fallback string

const (
	FallbackSkip Fallback = "skip"
)

// Limits are enforced independently for every mount.
type Limits struct {
	MaxConcurrency int
	QueueSize      int
	Deadline       time.Duration
	Breaker        BreakerLimits
}

// BreakerLimits controls mount-local circuit breaking.
type BreakerLimits struct {
	FailureThreshold int
	OpenFor          time.Duration
	HalfOpenProbes   int
}

// MountSpec fixes one plugin instance to one stage.
type MountSpec struct {
	Resource         string
	Namespace        string
	ID               string
	PluginKey        string
	VersionID        string
	Category         plugin.Category
	Carrier          plugin.Runtime
	ImplementationID string
	Stage            string
	Config           []byte
	Required         bool
	Fallback         Fallback
	Limits           Limits
	// Revoked retains a denied mount without starting its factory during restore.
	Revoked bool

	// Governance is projected verbatim from planv1.Stage. A zero value keeps
	// the fail-closed default used by plans compiled before schema governance.
	Governance plugin.MountGovernance
}

// Plan is the immutable runtime portion of one execution-plan revision.
type Plan struct {
	ReleaseGroup     string
	Revision         string
	Mounts           []MountSpec
	HostCapabilities plugin.CapabilitySet
	PluginUse        PluginUseGuard
	// PermissionsByMount is trusted, local host policy, never wire plan or
	// plugin configuration. An absent mount has no grants. Core currently
	// grants no privileged host access to request stages.
	PermissionsByMount map[string][]string
	// CarrierCapabilities overrides the default host set for a carrier. A
	// present nil set explicitly denies all capability claims.
	CarrierCapabilities map[plugin.Runtime]plugin.CapabilitySet
}

// Host prepares plugin snapshots and atomically switches the snapshot used by
// new requests. A request pins one snapshot until all of its stage calls and
// lease cleanup are complete.
type Host struct {
	registry *registry.Registry

	mu     sync.RWMutex
	active *Snapshot
	closed bool
}

// NewHost creates a host backed by an immutable factory registry.
func NewHost(r *registry.Registry) *Host {
	return &Host{registry: r}
}

// RegisteredManifests lists the immutable factory manifests for host wiring.
func (h *Host) RegisteredManifests() []plugin.Manifest {
	if h == nil || h.registry == nil {
		return nil
	}
	return h.registry.List()
}

// Prepare validates and warms every mount. Any failure closes all instances
// already created for this candidate and leaves the active snapshot unchanged.
func (h *Host) Prepare(ctx context.Context, plan Plan) (*Snapshot, error) {
	if h == nil || h.registry == nil {
		return nil, fmt.Errorf("plugin runtime: nil registry")
	}
	if plan.Revision == "" {
		return nil, fmt.Errorf("plugin runtime: revision is required")
	}

	snapshot := &Snapshot{
		host:      h,
		revision:  plan.Revision,
		mounts:    make(map[string]*mount, len(plan.Mounts)),
		pluginUse: plan.PluginUse,
	}
	h.mu.RLock()
	active := h.active
	h.mu.RUnlock()
	for _, spec := range plan.Mounts {
		if active != nil && !spec.Revoked {
			if old, ok := active.mounts[spec.ID]; ok && !old.spec.Revoked && old.spec.PluginKey != spec.PluginKey {
				if err := h.registry.ValidateStateCompatibility(old.spec.PluginKey, spec.PluginKey); err != nil {
					_ = snapshot.closeInstances(ctx)
					return nil, fmt.Errorf("plugin runtime: mount %s: %w", spec.ID, err)
				}
			}
		}
		if err := snapshot.prepareMount(ctx, h.registry, spec, plan); err != nil {
			_ = snapshot.closeInstances(ctx)
			return nil, err
		}
	}
	return snapshot, nil
}

// Activate atomically makes a prepared snapshot visible to new pins. The
// previous snapshot retires immediately but closes only after its last pin.
func (h *Host) Activate(snapshot *Snapshot) error {
	if snapshot == nil || snapshot.host != h {
		return fmt.Errorf("plugin runtime: snapshot belongs to another host")
	}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return fmt.Errorf("plugin runtime: host is closed")
	}
	snapshot.mu.Lock()
	if snapshot.activated || snapshot.retired {
		snapshot.mu.Unlock()
		h.mu.Unlock()
		return fmt.Errorf("plugin runtime: snapshot is not activatable")
	}
	snapshot.activated = true
	snapshot.mu.Unlock()
	old := h.active
	h.active = snapshot
	h.mu.Unlock()

	if old != nil {
		old.retire()
	}
	return nil
}

// Pin returns a stage handle bound to the currently active snapshot.
func (h *Host) Pin(mountID string) (*Ref, error) {
	h.mu.RLock()
	active := h.active
	if h.closed || active == nil {
		h.mu.RUnlock()
		return nil, fmt.Errorf("plugin runtime: no active snapshot")
	}
	ref, err := active.pin(mountID)
	h.mu.RUnlock()
	return ref, err
}

// Close stops new pins, retires the active snapshot, and waits for already
// pinned requests only until ctx expires.
func (h *Host) Close(ctx context.Context) error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	active := h.active
	h.active = nil
	h.mu.Unlock()
	if active == nil {
		return nil
	}
	active.retire()
	return active.waitClosed(ctx)
}

// Snapshot is a fully warmed immutable plugin revision.
type Snapshot struct {
	host      *Host
	revision  string
	mounts    map[string]*mount
	pluginUse PluginUseGuard

	mu        sync.Mutex
	refs      int
	activated bool
	retired   bool
	closed    bool
	closeErr  error
	closedCh  chan struct{}
}

// Discard closes a candidate that was prepared but never activated.
func (s *Snapshot) Discard() {
	s.mu.Lock()
	if s.activated || s.retired {
		s.mu.Unlock()
		return
	}
	s.retired = true
	s.mu.Unlock()
	s.finishClose(context.Background())
}

func (s *Snapshot) prepareMount(ctx context.Context, r *registry.Registry, spec MountSpec, plan Plan) error {
	if spec.ID == "" || spec.PluginKey == "" || spec.Stage == "" {
		return fmt.Errorf("plugin runtime: mount id, plugin key, and stage are required")
	}
	if _, exists := s.mounts[spec.ID]; exists {
		return fmt.Errorf("plugin runtime: duplicate mount %q", spec.ID)
	}
	if spec.Revoked {
		s.mounts[spec.ID] = &mount{spec: spec}
		return nil
	}
	factory, ok := r.Get(spec.PluginKey)
	if !ok {
		return fmt.Errorf("plugin runtime: plugin %s not registered", spec.PluginKey)
	}
	manifest := factory.Manifest()
	if spec.Carrier != "" && spec.Carrier != manifest.Runtime {
		return fmt.Errorf("plugin runtime: mount %s carrier %q does not match %q", spec.ID, spec.Carrier, manifest.Runtime)
	}
	identity := manifest.ImplementationID
	if approved, ok := factory.(registry.ApprovalProvider); ok {
		identity = approved.PlanIdentity()
	}
	if (spec.ImplementationID != "" || identity != manifest.ImplementationID) && spec.ImplementationID != identity {
		return fmt.Errorf("plugin runtime: mount %s implementation differs from the pinned version", spec.ID)
	}
	if spec.Category != "" && spec.Category != manifest.Category {
		return fmt.Errorf("plugin runtime: mount %s category %q does not match %q", spec.ID, spec.Category, manifest.Category)
	}
	host, ok := plan.CarrierCapabilities[manifest.Runtime]
	if !ok {
		host = plan.HostCapabilities
	}
	grants := plan.PermissionsByMount[spec.ID]
	for _, permission := range manifest.Permissions {
		if !slices.Contains(grants, permission) {
			return fmt.Errorf("plugin runtime: mount %s is not granted permission %q", spec.ID, permission)
		}
	}
	projection, err := plugin.ProjectStage(manifest, spec.Stage, host, grants)
	if err != nil {
		return fmt.Errorf("plugin runtime: mount %s: %w", spec.ID, err)
	}
	if err := plugin.ValidateGovernance(manifest, spec.Stage, spec.Required, spec.Governance); err != nil {
		return fmt.Errorf("plugin runtime: mount %s: %w", spec.ID, err)
	}
	if spec.Fallback != "" && spec.Fallback != FallbackSkip {
		return fmt.Errorf("plugin runtime: mount %s has unsupported fallback %q", spec.ID, spec.Fallback)
	}
	if spec.Required && spec.Fallback != "" {
		return fmt.Errorf("plugin runtime: required mount %s cannot declare fallback", spec.ID)
	}
	if spec.Governance.FailurePolicy == plugin.FailurePolicySkip && spec.Fallback != FallbackSkip {
		return fmt.Errorf("plugin runtime: mount %s declares skip policy without matching fallback", spec.ID)
	}
	if spec.Governance.FailurePolicy == plugin.FailurePolicyFailClosed && spec.Fallback != "" {
		return fmt.Errorf("plugin runtime: mount %s declares fail_closed with a fallback", spec.ID)
	}
	if spec.TimeoutMillis() > 0 && spec.Limits.Deadline > 0 && spec.TimeoutMillis() != spec.Limits.Deadline {
		return fmt.Errorf("plugin runtime: mount %s has conflicting timeoutMillis and limit deadline", spec.ID)
	}
	if timeout := spec.TimeoutMillis(); timeout > 0 {
		spec.Limits.Deadline = timeout
	}
	if err := r.ValidateConfig(spec.PluginKey, spec.Config); err != nil {
		return fmt.Errorf("plugin runtime: mount %s: %w", spec.ID, err)
	}
	warmCtx := ctx
	if s.pluginUse != nil && spec.VersionID != "" {
		if err := s.pluginUse.CheckPlugin(spec.VersionID); err != nil {
			return fmt.Errorf("plugin runtime: warm mount %s: %w", spec.ID, err)
		}
		var release func()
		warmCtx, release = trackPlugin(ctx, s.pluginUse, spec.VersionID)
		defer release()
	}
	if err := warmCtx.Err(); err != nil {
		return fmt.Errorf("plugin runtime: warm mount %s: %w", spec.ID, err)
	}
	var instance plugin.Instance
	if scoped, ok := factory.(interface {
		CreateForMount(context.Context, []byte, registry.MountScope) (plugin.Instance, error)
	}); ok {
		instance, err = scoped.CreateForMount(warmCtx, spec.Config, registry.MountScope{Resource: spec.Resource, MountID: spec.ID, Namespace: spec.Namespace, ReleaseGroup: plan.ReleaseGroup, Stage: spec.Stage})
	} else {
		instance, err = factory.Create(warmCtx, spec.Config)
	}
	if err != nil {
		return fmt.Errorf("plugin runtime: warm mount %s: %w", spec.ID, err)
	}
	if instance == nil {
		return fmt.Errorf("plugin runtime: warm mount %s: factory returned nil instance", spec.ID)
	}
	if err := warmCtx.Err(); err != nil {
		_ = instance.Close(ctx)
		return fmt.Errorf("plugin runtime: warm mount %s: %w", spec.ID, err)
	}
	if !supportsStage(instance, manifest.Category, spec.Stage) {
		_ = instance.Close(ctx)
		return fmt.Errorf("plugin runtime: mount %s instance does not implement %s", spec.ID, spec.Stage)
	}
	normalized := normalizeSpec(spec)
	if normalized.Category == "" {
		normalized.Category = manifest.Category
	}
	g := newGovernor(spec.Limits)
	g.observer = normalized.Stage == plugin.StageConsumeEvents
	s.mounts[spec.ID] = &mount{
		spec:       normalized,
		manifest:   manifest,
		instance:   instance,
		governor:   g,
		projection: projection,
	}
	return nil
}

func (s *Snapshot) pin(mountID string) (*Ref, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.retired || s.closed {
		return nil, fmt.Errorf("plugin runtime: snapshot %s is retired", s.revision)
	}
	m, ok := s.mounts[mountID]
	if !ok {
		return nil, fmt.Errorf("plugin runtime: mount %s not found", mountID)
	}
	s.refs++
	return &Ref{snapshot: s, mount: m}, nil
}

func (s *Snapshot) retire() {
	s.mu.Lock()
	if s.retired {
		s.mu.Unlock()
		return
	}
	s.retired = true
	shouldClose := s.refs == 0
	s.mu.Unlock()
	if shouldClose {
		s.finishClose(context.Background())
	}
}

func (s *Snapshot) release() {
	s.mu.Lock()
	if s.refs > 0 {
		s.refs--
	}
	shouldClose := s.retired && s.refs == 0 && !s.closed
	s.mu.Unlock()
	if shouldClose {
		s.finishClose(context.Background())
	}
}

func (s *Snapshot) finishClose(ctx context.Context) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	if s.closedCh == nil {
		s.closedCh = make(chan struct{})
	}
	ch := s.closedCh
	s.mu.Unlock()

	err := s.closeInstances(ctx)
	s.mu.Lock()
	s.closeErr = err
	close(ch)
	s.mu.Unlock()
}

func (s *Snapshot) closeInstances(ctx context.Context) error {
	var joined error
	for _, m := range s.mounts {
		if m.instance == nil {
			continue
		}
		if err := m.instance.Close(ctx); err != nil {
			joined = errors.Join(joined, fmt.Errorf("close mount %s: %w", m.spec.ID, err))
		}
	}
	return joined
}

func (s *Snapshot) waitClosed(ctx context.Context) error {
	s.mu.Lock()
	if s.closedCh == nil {
		s.closedCh = make(chan struct{})
	}
	ch := s.closedCh
	closed := s.closed
	s.mu.Unlock()
	if closed {
		select {
		case <-ch:
			s.mu.Lock()
			err := s.closeErr
			s.mu.Unlock()
			return err
		default:
		}
	}
	select {
	case <-ch:
		s.mu.Lock()
		err := s.closeErr
		s.mu.Unlock()
		return err
	case <-ctx.Done():
		return fmt.Errorf("plugin runtime: wait for snapshot close: %w", ctx.Err())
	}
}

func (s MountSpec) TimeoutMillis() time.Duration {
	return s.Governance.StageTimeout()
}

func cloneCapabilities(in plugin.CapabilitySet) plugin.CapabilitySet {
	if in == nil {
		return nil
	}
	out := make(plugin.CapabilitySet, len(in))
	maps.Copy(out, in)
	return out
}

type mount struct {
	spec       MountSpec
	manifest   plugin.Manifest
	instance   plugin.Instance
	governor   *governor
	projection plugin.StageProjection

	degraded atomic.Uint64
	callID   atomic.Uint64
}

// Ref pins one plugin version and mount for a request lifetime.
type Ref struct {
	snapshot *Snapshot
	mount    *mount
	released atomic.Bool
}

// Release drops this request's reference. It is idempotent.
func (r *Ref) Release() {
	if r == nil || r.snapshot == nil || !r.released.CompareAndSwap(false, true) {
		return
	}
	r.snapshot.release()
}

// DegradedCount reports calls skipped by the mount's declared fallback.
func (r *Ref) DegradedCount() uint64 {
	if r == nil || r.mount == nil {
		return 0
	}
	return r.mount.degraded.Load()
}

// Projection returns the validated stage/permission projection fixed at warmup.
func (r *Ref) Projection() (plugin.StageProjection, bool) {
	if r == nil || r.mount == nil {
		return plugin.StageProjection{}, false
	}
	out := r.mount.projection
	out.MountID = r.mount.spec.ID
	out.Permissions = slices.Clone(out.Permissions)
	out.Capabilities = cloneCapabilities(out.Capabilities)
	return out, true
}

// Authenticate invokes an Auth mount with only the Auth projection.
func (r *Ref) Authenticate(ctx context.Context, call plugin.CallContext, in plugin.AuthInput) (plugin.AuthResult, error) {
	value, err := r.invoke(ctx, call, plugin.StageAuthenticate, func(ctx context.Context) (any, error) {
		return r.mount.instance.(plugin.Authenticator).Authenticate(ctx, in)
	})
	if err != nil || value == nil {
		return plugin.AuthResult{}, err
	}
	return value.(plugin.AuthResult), nil
}

// RequestAdmit invokes once-per-logical-request admission.
func (r *Ref) RequestAdmit(ctx context.Context, call plugin.CallContext, in plugin.RequestAdmitInput) (plugin.AdmitResult, error) {
	value, err := r.invoke(ctx, call, plugin.StageRequestAdmit, func(ctx context.Context) (any, error) {
		return r.mount.instance.(plugin.RequestAdmittor).RequestAdmit(ctx, in)
	})
	if err != nil || value == nil {
		return plugin.AdmitResult{}, err
	}
	return value.(plugin.AdmitResult), nil
}

// Identify invokes a Protocol Identify mount.
func (r *Ref) Identify(ctx context.Context, call plugin.CallContext, method, path string) (string, error) {
	value, err := r.invoke(ctx, call, plugin.StageIdentify, func(ctx context.Context) (any, error) {
		return r.mount.instance.(plugin.Identifier).Identify(ctx, method, path)
	})
	if err != nil || value == nil {
		return "", err
	}
	return value.(string), nil
}

// Decode invokes a Protocol Decode mount.
func (r *Ref) Decode(ctx context.Context, call plugin.CallContext, body []byte) (meta.RequestMeta, error) {
	value, err := r.invoke(ctx, call, plugin.StageDecode, func(ctx context.Context) (any, error) {
		return r.mount.instance.(plugin.Decoder).Decode(ctx, body)
	})
	if err != nil || value == nil {
		return meta.RequestMeta{}, err
	}
	return value.(meta.RequestMeta), nil
}

// Encode invokes a Protocol Encode mount.
func (r *Ref) Encode(ctx context.Context, call plugin.CallContext, status int, body []byte) ([]byte, error) {
	value, err := r.invoke(ctx, call, plugin.StageEncode, func(ctx context.Context) (any, error) {
		return r.mount.instance.(plugin.Encoder).Encode(ctx, status, body)
	})
	if err != nil || value == nil {
		return nil, err
	}
	return value.([]byte), nil
}

// EncodeUpstream invokes a Protocol upstream encoder.
func (r *Ref) EncodeUpstream(ctx context.Context, call plugin.CallContext, in plugin.ExecuteInput) (body []byte, headers map[string]string, err error) {
	type encoded struct {
		body    []byte
		headers map[string]string
	}
	value, err := r.invoke(ctx, call, plugin.StageEncodeUpstream, func(ctx context.Context) (any, error) {
		body, headers, err := r.mount.instance.(plugin.UpstreamEncoder).EncodeUpstream(ctx, in)
		return encoded{body: body, headers: headers}, err
	})
	if err != nil || value == nil {
		return nil, nil, err
	}
	result := value.(encoded)
	return result.body, result.headers, nil
}

// DecodeUpstream invokes a Protocol upstream decoder.
func (r *Ref) DecodeUpstream(ctx context.Context, call plugin.CallContext, status int, headers map[string]string, body []byte) (meta.RequestMeta, error) {
	value, err := r.invoke(ctx, call, plugin.StageDecodeUpstream, func(ctx context.Context) (any, error) {
		return r.mount.instance.(plugin.UpstreamDecoder).DecodeUpstream(ctx, status, headers, body)
	})
	if err != nil || value == nil {
		return meta.RequestMeta{}, err
	}
	return value.(meta.RequestMeta), nil
}

// Select invokes an L1 selector.
func (r *Ref) Select(ctx context.Context, call plugin.CallContext, in plugin.L1DecisionInput) (plugin.SelectResult, error) {
	value, err := r.invoke(ctx, call, plugin.StageSelect, func(ctx context.Context) (any, error) {
		return r.mount.instance.(plugin.L1Selector).Select(ctx, in)
	})
	if err != nil || value == nil {
		return plugin.SelectResult{}, err
	}
	return value.(plugin.SelectResult), nil
}

// Match invokes an L1 matcher.
func (r *Ref) Match(ctx context.Context, call plugin.CallContext, in plugin.L1DecisionInput) (plugin.MatchResult, error) {
	value, err := r.invoke(ctx, call, plugin.StageMatch, func(ctx context.Context) (any, error) {
		return r.mount.instance.(plugin.L1Matcher).Match(ctx, in)
	})
	if err != nil || value == nil {
		return plugin.MatchResult{}, err
	}
	return value.(plugin.MatchResult), nil
}

// FilterL1 invokes an L1 filter.
func (r *Ref) FilterL1(ctx context.Context, call plugin.CallContext, in plugin.L1DecisionInput) (plugin.FilterResult, error) {
	value, err := r.invoke(ctx, call, plugin.StageFilter, func(ctx context.Context) (any, error) {
		return r.mount.instance.(plugin.L1Filterer).Filter(ctx, in)
	})
	if err != nil || value == nil {
		return plugin.FilterResult{}, err
	}
	return value.(plugin.FilterResult), nil
}

// Admit invokes pool-scoped admission.
func (r *Ref) Admit(ctx context.Context, call plugin.CallContext, in plugin.PoolAdmitInput) (plugin.AdmitResult, error) {
	value, err := r.invoke(ctx, call, plugin.StageAdmit, func(ctx context.Context) (any, error) {
		return r.mount.instance.(plugin.L1Admittor).Admit(ctx, in)
	})
	if err != nil || value == nil {
		return plugin.AdmitResult{}, err
	}
	return value.(plugin.AdmitResult), nil
}

// Failover invokes an L1 failover policy.
func (r *Ref) Failover(ctx context.Context, call plugin.CallContext, in plugin.FailoverInput) (plugin.FailoverResult, error) {
	value, err := r.invoke(ctx, call, plugin.StageFailover, func(ctx context.Context) (any, error) {
		return r.mount.instance.(plugin.L1FailOverer).Failover(ctx, in)
	})
	if err != nil || value == nil {
		return plugin.FailoverResult{}, err
	}
	return value.(plugin.FailoverResult), nil
}

// FilterL2 invokes an L2 filter.
func (r *Ref) FilterL2(ctx context.Context, call plugin.CallContext, in plugin.L2DecisionInput) (plugin.FilterResult, error) {
	value, err := r.invoke(ctx, call, plugin.StageFilter, func(ctx context.Context) (any, error) {
		return r.mount.instance.(plugin.L2Filterer).Filter(ctx, in)
	})
	if err != nil || value == nil {
		return plugin.FilterResult{}, err
	}
	return value.(plugin.FilterResult), nil
}

// Score invokes an L2 scorer.
func (r *Ref) Score(ctx context.Context, call plugin.CallContext, in plugin.L2DecisionInput) (plugin.ScoreResult, error) {
	value, err := r.invoke(ctx, call, plugin.StageScore, func(ctx context.Context) (any, error) {
		return r.mount.instance.(plugin.L2Scorer).Score(ctx, in)
	})
	if err != nil || value == nil {
		return plugin.ScoreResult{}, err
	}
	return value.(plugin.ScoreResult), nil
}

// Pick invokes an L2 picker.
func (r *Ref) Pick(ctx context.Context, call plugin.CallContext, in plugin.L2DecisionInput) (plugin.PickResult, error) {
	value, err := r.invoke(ctx, call, plugin.StagePick, func(ctx context.Context) (any, error) {
		return r.mount.instance.(plugin.L2Picker).Pick(ctx, in)
	})
	if err != nil || value == nil {
		return plugin.PickResult{}, err
	}
	return value.(plugin.PickResult), nil
}

// ReleaseInflight clears an optional picker-local optimistic penalty when the
// selected attempt finishes. It does not expose a general plugin lifecycle
// hook; durable reservations continue to use L2PostScheduler leases.
func (r *Ref) ReleaseInflight(candidateID string) {
	if r == nil || r.mount == nil || r.released.Load() {
		return
	}
	if releaser, ok := r.mount.instance.(interface{ ReleaseInflight(string) }); ok {
		releaser.ReleaseInflight(candidateID)
	}
}

// PostSchedule invokes endpoint-scoped admission.
func (r *Ref) PostSchedule(ctx context.Context, call plugin.CallContext, in plugin.PostScheduleInput) (plugin.AdmitResult, error) {
	value, err := r.invoke(ctx, call, plugin.StagePostSchedule, func(ctx context.Context) (any, error) {
		return r.mount.instance.(plugin.L2PostScheduler).PostSchedule(ctx, in)
	})
	if err != nil || value == nil {
		return plugin.AdmitResult{}, err
	}
	return value.(plugin.AdmitResult), nil
}

// RenewLease invokes lifecycle cleanup on the exact pinned plugin instance
// that created the lease.
func (r *Ref) RenewLease(ctx context.Context, call plugin.CallContext, lease plugin.Lease, idempotencyKey string) (plugin.Lease, error) {
	value, err := r.invoke(ctx, call, plugin.StageRenewLease, func(ctx context.Context) (any, error) {
		return r.mount.instance.(leaseLifecycle).RenewLease(ctx, lease, idempotencyKey)
	})
	if err != nil || value == nil {
		return plugin.Lease{}, err
	}
	return value.(plugin.Lease), nil
}

// ReleaseLease invokes lifecycle cleanup on the pinned version.
func (r *Ref) ReleaseLease(ctx context.Context, call plugin.CallContext, lease plugin.Lease, idempotencyKey string) error {
	_, err := r.invoke(ctx, call, plugin.StageReleaseLease, func(ctx context.Context) (any, error) {
		return struct{}{}, r.mount.instance.(leaseLifecycle).ReleaseLease(ctx, lease, idempotencyKey)
	})
	return err
}

// OnFinish invokes lifecycle completion on the pinned version.
func (r *Ref) OnFinish(ctx context.Context, call plugin.CallContext, lease plugin.Lease, reason plugin.FinishReason) error {
	_, err := r.invoke(ctx, call, plugin.StageOnFinish, func(ctx context.Context) (any, error) {
		return struct{}{}, r.mount.instance.(leaseLifecycle).OnFinish(ctx, lease, reason)
	})
	return err
}

// Transform invokes the transform stage fixed by this mount.
func (r *Ref) Transform(ctx context.Context, call plugin.CallContext, in plugin.TransformInput) (plugin.TransformResult, error) {
	stage := r.mount.spec.Stage
	in.Stage = stage
	value, err := r.invoke(ctx, call, stage, func(ctx context.Context) (any, error) {
		return r.mount.instance.(plugin.Transformer).Transform(ctx, in)
	})
	if err != nil || value == nil {
		return plugin.TransformResult{}, err
	}
	return value.(plugin.TransformResult), nil
}

// CollectSignals invokes a metrics collector.
func (r *Ref) CollectSignals(ctx context.Context, call plugin.CallContext, in plugin.CollectSignalsInput) (plugin.SignalBatch, error) {
	value, err := r.invoke(ctx, call, plugin.StageCollectSignals, func(ctx context.Context) (any, error) {
		return r.mount.instance.(plugin.MetricsCollector).CollectSignals(ctx, in)
	})
	if err != nil || value == nil {
		return plugin.SignalBatch{}, err
	}
	return value.(plugin.SignalBatch), nil
}

// Execute invokes an upstream executor. The executor receives only the
// host-validated execution projection.
func (r *Ref) Execute(ctx context.Context, call plugin.CallContext, in plugin.ExecuteInput) (plugin.ExecuteResult, error) {
	value, err := r.invoke(ctx, call, plugin.StageExecute, func(ctx context.Context) (any, error) {
		return r.mount.instance.(plugin.UpstreamExecutor).Execute(ctx, in)
	})
	if err != nil || value == nil {
		return plugin.ExecuteResult{}, err
	}
	return value.(plugin.ExecuteResult), nil
}

// ConsumeEvents invokes an observer with only the bounded event projection.
func (r *Ref) ConsumeEvents(ctx context.Context, call plugin.CallContext, batch plugin.EventBatch) (plugin.EventAck, error) {
	value, err := r.invoke(ctx, call, plugin.StageConsumeEvents, func(ctx context.Context) (any, error) {
		return r.mount.instance.(plugin.Observer).ConsumeEvents(ctx, batch)
	})
	if err != nil || value == nil {
		return plugin.EventAck{Dropped: len(batch.Events)}, err
	}
	return value.(plugin.EventAck), nil
}

func (r *Ref) invoke(
	ctx context.Context,
	call plugin.CallContext,
	stage string,
	fn func(context.Context) (any, error),
) (any, error) {
	if r == nil || r.mount == nil || r.released.Load() {
		return nil, plugin.NewError(plugin.KindUnavailable, "released_mount", "plugin mount reference is released")
	}
	if !authorizedStage(r.mount.spec.Stage, stage) {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "wrong_stage", "plugin mount is not authorized for this stage")
	}
	// Lifecycle calls for already granted leases are not admission. Keep
	// renew/finish/release available on the pinned instance until cleanup.
	newUse := !leaseLifecycleStage(stage)
	if newUse || r.mount.spec.Revoked {
		if err := r.checkUse(ctx); err != nil {
			return r.callFailure(stage, err)
		}
	}
	call.MountID = r.mount.spec.ID
	call.PlanRevision = r.snapshot.revision
	call.PluginVersionID = r.mount.manifest.Key()
	if call.CallID == "" {
		call.CallID = fmt.Sprintf("%s-%d", call.MountID, r.mount.callID.Add(1))
	}
	terminalCleanup := stage == plugin.StageReleaseLease || stage == plugin.StageOnFinish
	value, err := r.mount.governor.call(ctx, call, terminalCleanup, func(workCtx context.Context) (any, error) {
		if err := workCtx.Err(); err != nil {
			return nil, err
		}
		// The governor can return before a timed-out plugin worker exits.
		// Keep the instance alive for that worker as well as for the caller.
		snapshot := r.snapshot
		snapshot.mu.Lock()
		if snapshot.closed || r.released.Load() {
			snapshot.mu.Unlock()
			return nil, hostCallError{plugin.NewError(plugin.KindUnavailable, "released_mount", "plugin mount reference is released")}
		}
		snapshot.refs++
		snapshot.mu.Unlock()
		defer snapshot.release()
		if !newUse {
			return r.invokeInstance(workCtx, stage, fn)
		}
		tracked, release, err := r.beginUse(workCtx)
		defer release()
		if err != nil {
			return nil, hostCallError{err}
		}
		value, err := r.invokeInstance(tracked, stage, fn)
		if err != nil && workCtx.Err() == nil && tracked.Err() != nil {
			return nil, hostCallError{context.Cause(tracked)}
		}
		return value, err
	})
	if err == nil || !newUse {
		return value, err
	}
	return r.callFailure(stage, err)
}

func (r *Ref) callFailure(stage string, err error) (any, error) {
	if r.mount.spec.Fallback == FallbackSkip {
		r.mount.degraded.Add(1)
		// Only the observer can report dropped events via a successful ACK.
		if stage == plugin.StageConsumeEvents {
			return nil, err
		}
		return nil, nil
	}
	return nil, err
}

type leaseLifecycle interface {
	RenewLease(context.Context, plugin.Lease, string) (plugin.Lease, error)
	ReleaseLease(context.Context, plugin.Lease, string) error
	OnFinish(context.Context, plugin.Lease, plugin.FinishReason) error
}

func authorizedStage(mounted, invoked string) bool {
	if mounted == invoked {
		return true
	}
	if !leaseLifecycleStage(invoked) {
		return false
	}
	return mounted == plugin.StageRequestAdmit || mounted == plugin.StageAdmit || mounted == plugin.StagePostSchedule
}

func leaseLifecycleStage(stage string) bool {
	return stage == plugin.StageRenewLease || stage == plugin.StageReleaseLease || stage == plugin.StageOnFinish
}

func normalizeSpec(spec MountSpec) MountSpec {
	if spec.Limits.MaxConcurrency <= 0 {
		spec.Limits.MaxConcurrency = 64
	}
	if spec.Limits.QueueSize < 0 {
		spec.Limits.QueueSize = 0
	}
	if spec.Limits.Breaker.FailureThreshold <= 0 {
		spec.Limits.Breaker.FailureThreshold = 5
	}
	if spec.Limits.Breaker.OpenFor <= 0 {
		spec.Limits.Breaker.OpenFor = 30 * time.Second
	}
	if spec.Limits.Breaker.HalfOpenProbes <= 0 {
		spec.Limits.Breaker.HalfOpenProbes = 1
	}
	return spec
}

func supportsStage(instance plugin.Instance, category plugin.Category, stage string) bool {
	switch stage {
	case plugin.StageIdentify:
		_, ok := instance.(plugin.Identifier)
		return category == plugin.CategoryProtocol && ok
	case plugin.StageDecode:
		_, ok := instance.(plugin.Decoder)
		return category == plugin.CategoryProtocol && ok
	case plugin.StageEncode:
		_, ok := instance.(plugin.Encoder)
		return category == plugin.CategoryProtocol && ok
	case plugin.StageEncodeUpstream:
		_, ok := instance.(plugin.UpstreamEncoder)
		return category == plugin.CategoryProtocol && ok
	case plugin.StageDecodeUpstream:
		_, ok := instance.(plugin.UpstreamDecoder)
		return category == plugin.CategoryProtocol && ok
	case plugin.StageAuthenticate:
		_, ok := instance.(plugin.Authenticator)
		return category == plugin.CategoryAuth && ok
	case plugin.StageRequestAdmit:
		_, ok := instance.(plugin.RequestAdmittor)
		return category == plugin.CategoryL1 && ok
	case plugin.StageMatch:
		_, ok := instance.(plugin.L1Matcher)
		return category == plugin.CategoryL1 && ok
	case plugin.StageFilter:
		if category == plugin.CategoryL1 {
			_, ok := instance.(plugin.L1Filterer)
			return ok
		}
		_, ok := instance.(plugin.L2Filterer)
		return category == plugin.CategoryL2 && ok
	case plugin.StageSelect:
		_, ok := instance.(plugin.L1Selector)
		return category == plugin.CategoryL1 && ok
	case plugin.StageAdmit:
		_, ok := instance.(plugin.L1Admittor)
		return category == plugin.CategoryL1 && ok
	case plugin.StageFailover:
		_, ok := instance.(plugin.L1FailOverer)
		return category == plugin.CategoryL1 && ok
	case plugin.StageScore:
		_, ok := instance.(plugin.L2Scorer)
		return category == plugin.CategoryL2 && ok
	case plugin.StagePick:
		_, ok := instance.(plugin.L2Picker)
		return category == plugin.CategoryL2 && ok
	case plugin.StagePostSchedule:
		_, ok := instance.(plugin.L2PostScheduler)
		return category == plugin.CategoryL2 && ok
	case plugin.StagePreRoute, plugin.StageUpstream, plugin.StageResponse:
		_, ok := instance.(plugin.Transformer)
		return category == plugin.CategoryTransform && ok
	case plugin.StageCollectSignals:
		_, ok := instance.(plugin.MetricsCollector)
		return category == plugin.CategoryMetricsCollector && ok
	case plugin.StageConsumeEvents:
		_, ok := instance.(plugin.Observer)
		return category == plugin.CategoryObserver && ok
	case plugin.StageExecute:
		_, ok := instance.(plugin.UpstreamExecutor)
		return category == plugin.CategoryUpstreamExecutor && ok
	case plugin.StageRenewLease, plugin.StageReleaseLease, plugin.StageOnFinish:
		_, ok := instance.(leaseLifecycle)
		return (category == plugin.CategoryL1 || category == plugin.CategoryL2) && ok
	default:
		return false
	}
}

// invokeInstance runs inside the governor worker, after use checks. A timeout
// observed by the dispatcher does not establish that this function returned.
func (r *Ref) invokeInstance(ctx context.Context, stage string, fn func(context.Context) (any, error)) (any, error) {
	trace, record := attribution.Invocation(ctx)
	if trace == nil {
		return fn(ctx)
	}
	m := r.mount
	if stage == plugin.StageConsumeEvents {
		record.ReceiverMount, record.ReceiverStage = m.spec.ID, stage
		record.Receiver, record.ReceiverVersion = m.manifest.Name, m.manifest.Version
		record.ReceiverImplementationID, record.ReceiverCarrier = m.manifest.ImplementationID, string(m.manifest.Runtime)
	} else {
		record.MountID, record.Stage = m.spec.ID, stage
		record.Implementation, record.Version = m.manifest.Name, m.manifest.Version
		record.ImplementationID, record.Carrier = m.manifest.ImplementationID, string(m.manifest.Runtime)
	}
	record.Phase = "called"
	trace.Publish(record)
	value, err := fn(ctx)
	record.Phase, record.Result = "returned", attribution.Outcome(err)
	if err == nil {
		switch result := value.(type) {
		case plugin.AuthResult:
			if result.Rejected || result.Subject.ID == "" {
				record.Result = "rejected"
			}
		case plugin.AdmitResult:
			if result.Rejected {
				record.Result = "rejected"
			}
		case plugin.EventAck:
			if result.Dropped > 0 {
				record.Result = "dropped"
			}
		}
	}
	trace.Publish(record)
	return value, err
}
