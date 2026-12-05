// Package plan holds the data-plane view of the applied execution plan.
package plan

import (
	"maps"
	"sync"
	"sync/atomic"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
)

// Identity identifies one immutable applied plan.
type Identity struct {
	ReleaseGroup string
	Revision     string
	Digest       string
}

type snapshot struct {
	plan      planv1.Plan
	runtime   any
	reclaim   func()
	owner     *Holder
	refs      atomic.Int64
	retired   atomic.Bool
	reclaimed atomic.Bool
}

// Holder stores the currently applied plan for lock-free reads on the request path.
// Writers may block each other; Load never blocks on writers beyond an atomic pointer read.
type Holder struct {
	v atomic.Pointer[snapshot]
	w sync.Mutex // serializes Store, CompareAndSwap, and Clear

	hooksMu      sync.RWMutex
	reclaimHooks []func(Identity)
	idleHooks    []func()
	activePins   atomic.Int64
}

// Load returns the applied plan and whether one is present.
func (h *Holder) Load() (planv1.Plan, bool) {
	if h == nil {
		return planv1.Plan{}, false
	}
	snap := h.loadSnapshot()
	if snap == nil {
		return planv1.Plan{}, false
	}
	return Clone(snap.plan), true
}

// Store replaces the applied plan.
func (h *Holder) Store(p planv1.Plan) {
	h.StoreRuntime(p, nil, nil)
}

// StoreRuntime publishes an immutable plan and its runtime as one snapshot.
// reclaim runs after the snapshot is replaced and all runtime references are gone.
func (h *Holder) StoreRuntime(p planv1.Plan, runtime any, reclaim func()) {
	if h == nil {
		return
	}
	next := &snapshot{plan: Clone(p), runtime: runtime, reclaim: reclaim, owner: h}
	h.w.Lock()
	old := h.v.Load()
	h.v.Store(next)
	h.w.Unlock()
	old.retire()
}

// CompareAndSwap replaces the plan only when the current revision and digest match expect*.
// When no plan is applied, expectRevision and expectDigest must both be empty.
func (h *Holder) CompareAndSwap(expectRevision, expectDigest string, next planv1.Plan) bool {
	if h == nil {
		return false
	}
	h.w.Lock()
	current := h.v.Load()
	if current != nil {
		if current.plan.Revision != expectRevision || current.plan.Digest != expectDigest {
			h.w.Unlock()
			return false
		}
	} else if expectRevision != "" || expectDigest != "" {
		h.w.Unlock()
		return false
	}
	replacement := &snapshot{plan: Clone(next), owner: h}
	h.v.Store(replacement)
	h.w.Unlock()
	current.retire()
	return true
}

// Clear removes the applied plan.
func (h *Holder) Clear() {
	if h == nil {
		return
	}
	h.w.Lock()
	old := h.v.Load()
	h.v.Store(nil)
	h.w.Unlock()
	old.retire()
}

func (h *Holder) loadSnapshot() *snapshot {
	return h.v.Load()
}

// AddReclaimHook registers a callback invoked once after a retired plan loses
// its last reference. Hooks must return promptly.
func (h *Holder) AddReclaimHook(hook func(Identity)) {
	if h == nil || hook == nil {
		return
	}
	h.hooksMu.Lock()
	defer h.hooksMu.Unlock()
	h.reclaimHooks = append(h.reclaimHooks, hook)
}

// AddIdleHook registers a callback invoked whenever the number of request pins
// reaches zero. Consumers must recheck their own drain state in the callback.
func (h *Holder) AddIdleHook(hook func()) {
	if h == nil || hook == nil {
		return
	}
	h.hooksMu.Lock()
	defer h.hooksMu.Unlock()
	h.idleHooks = append(h.idleHooks, hook)
}

// ActivePins returns the number of request pins across current and retired plans.
func (h *Holder) ActivePins() int64 {
	if h == nil {
		return 0
	}
	return h.activePins.Load()
}

// PinForRequest pins the current immutable plan until Release is called.
func (h *Holder) PinForRequest() (*PinnedPlan, bool) {
	if h == nil {
		return nil, false
	}
	h.w.Lock()
	snap := h.v.Load()
	if snap == nil {
		h.w.Unlock()
		return nil, false
	}
	snap.refs.Add(1)
	h.activePins.Add(1)
	h.w.Unlock()
	return &PinnedPlan{snap: snap, view: snap.plan}, true
}

// PinnedPlan is a request-scoped immutable plan reference.
type PinnedPlan struct {
	snap     *snapshot
	view     planv1.Plan
	mu       sync.Mutex
	released bool
}

// Plan returns an isolated copy of the pinned execution plan.
func (p *PinnedPlan) Plan() planv1.Plan {
	if p == nil {
		return planv1.Plan{}
	}
	return Clone(p.view)
}

// Identity returns the pinned plan identity.
func (p *PinnedPlan) Identity() Identity {
	if p == nil {
		return Identity{}
	}
	return identityOf(p.view)
}

// Runtime returns the runtime published with this plan. It is valid until Release.
func (p *PinnedPlan) Runtime() any {
	if p == nil || p.snap == nil {
		return nil
	}
	return p.snap.runtime
}

// DiscoveryBindings returns the binding identities fixed for this request.
// Dynamic endpoint inventories remain outside the pin.
func (p *PinnedPlan) DiscoveryBindings() []planv1.DiscoveryBinding {
	if p == nil {
		return nil
	}
	return append([]planv1.DiscoveryBinding(nil), p.view.DiscoveryBindings...)
}

// PluginVersions returns the plugin implementations fixed for this request.
func (p *PinnedPlan) PluginVersions() []planv1.PinnedPluginVersion {
	if p == nil {
		return nil
	}
	return append([]planv1.PinnedPluginVersion(nil), p.view.PluginVersions...)
}

// RetainRuntime keeps the same snapshot alive for background work without
// counting it as an active request. It returns an idempotent release function,
// or nil if the request pin was already released.
func (p *PinnedPlan) RetainRuntime() func() {
	if p == nil || p.snap == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.released {
		return nil
	}
	snap := p.snap
	snap.refs.Add(1)
	return sync.OnceFunc(snap.release)
}

// Release drops this request's reference. It is safe to call more than once.
func (p *PinnedPlan) Release() {
	if p == nil || p.snap == nil {
		return
	}
	p.mu.Lock()
	if p.released {
		p.mu.Unlock()
		return
	}
	p.released = true
	p.mu.Unlock()

	snap := p.snap
	snap.release()
	if snap.owner.activePins.Add(-1) == 0 {
		snap.owner.fireIdle()
	}
}

func (s *snapshot) release() {
	s.refs.Add(-1)
	s.tryReclaim()
}

func (s *snapshot) retire() {
	if s == nil {
		return
	}
	s.retired.Store(true)
	s.tryReclaim()
}

func (s *snapshot) tryReclaim() {
	if s == nil || !s.retired.Load() || s.refs.Load() != 0 {
		return
	}
	if s.reclaimed.CompareAndSwap(false, true) {
		if s.reclaim != nil {
			s.reclaim()
		}
		s.owner.fireReclaim(identityOf(s.plan))
	}
}

func (h *Holder) fireReclaim(id Identity) {
	h.hooksMu.RLock()
	hooks := append(make([]func(Identity), 0, len(h.reclaimHooks)), h.reclaimHooks...)
	h.hooksMu.RUnlock()
	for _, hook := range hooks {
		hook(id)
	}
}

func (h *Holder) fireIdle() {
	h.hooksMu.RLock()
	hooks := append(make([]func(), 0, len(h.idleHooks)), h.idleHooks...)
	h.hooksMu.RUnlock()
	for _, hook := range hooks {
		hook()
	}
}

func identityOf(p planv1.Plan) Identity {
	return Identity{
		ReleaseGroup: p.ReleaseGroup,
		Revision:     p.Revision,
		Digest:       p.Digest,
	}
}

// Clone returns a deep copy suitable for crossing an ownership boundary.
func Clone(p planv1.Plan) planv1.Plan {
	out := p
	out.SelectedDeclarations = append([]planv1.ResourceVersion(nil), p.SelectedDeclarations...)
	out.EntryMatches = append([]planv1.EntryMatch(nil), p.EntryMatches...)
	out.AuthorizedRoutes = make([]planv1.AuthorizedRoute, len(p.AuthorizedRoutes))
	for i := range p.AuthorizedRoutes {
		out.AuthorizedRoutes[i] = p.AuthorizedRoutes[i]
		out.AuthorizedRoutes[i].PoolTargets = append(
			[]planv1.PoolTarget(nil),
			p.AuthorizedRoutes[i].PoolTargets...,
		)
		out.AuthorizedRoutes[i].RequiredCapabilities = append(
			[]string(nil),
			p.AuthorizedRoutes[i].RequiredCapabilities...,
		)
	}
	out.Pools = make([]planv1.BackendPool, len(p.Pools))
	for i := range p.Pools {
		out.Pools[i] = p.Pools[i]
		out.Pools[i].Capabilities = cloneMap(p.Pools[i].Capabilities)
		out.Pools[i].StaticEndpoints = make([]planv1.StaticEndpoint, len(p.Pools[i].StaticEndpoints))
		for j := range p.Pools[i].StaticEndpoints {
			out.Pools[i].StaticEndpoints[j] = p.Pools[i].StaticEndpoints[j]
			out.Pools[i].StaticEndpoints[j].Capabilities = cloneMap(
				p.Pools[i].StaticEndpoints[j].Capabilities,
			)
		}
	}
	out.DiscoveryBindings = append([]planv1.DiscoveryBinding(nil), p.DiscoveryBindings...)
	out.Stages = make([]planv1.Stage, len(p.Stages))
	for i := range p.Stages {
		out.Stages[i] = p.Stages[i]
		out.Stages[i].Config = append([]byte(nil), p.Stages[i].Config...)
		out.Stages[i].ConfigJSON = append([]byte(nil), p.Stages[i].ConfigJSON...)
	}
	out.PluginVersions = append([]planv1.PinnedPluginVersion(nil), p.PluginVersions...)
	out.CredentialVersions = append([]planv1.PinnedCredentialVersion(nil), p.CredentialVersions...)
	out.RequiredCapabilities = append(
		[]planv1.CapabilityRequirement(nil),
		p.RequiredCapabilities...,
	)
	out.Capabilities = append([]string(nil), p.Capabilities...)
	out.Bindings = cloneMap(p.Bindings)
	return out
}

func cloneMap(in map[string]string) map[string]string {
	return maps.Clone(in)
}
