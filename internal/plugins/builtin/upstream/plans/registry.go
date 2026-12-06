package plans

import (
	"fmt"
	"slices"
	"sync"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Validator checks a plan-type payload against the kernel-authorized pool
// before dispatch. Custom plan types register a Validator so new execution
// plans can plug into the gateway without editing the core validator switch.
type Validator func(raw []byte, planVersion string, granted GrantedPool, candidate plugin.Candidate) (ValidatedExecution, error)

// Registration binds a plan type to the executor plugin that can run it.
type Registration struct {
	PlanType          string
	ExecutorKey       string    // name@version
	SupportedEngines  []string  // empty means plan-type only (e.g. single-endpoint)
	ReferenceOnlyNote string    // non-empty when engines are reference/mock only
	Validate          Validator // optional custom validator for extension plan types
}

// Registry is the compile/warmup allow-list for execution plan types.
// Control-plane compilers and DP warmup must call Require before accepting a
// plan-producing L2 mount or an UpstreamExecutor that declares the type.
type Registry struct {
	mu     sync.RWMutex
	byType map[string]Registration
}

// NewRegistry returns an empty plan-type registry.
func NewRegistry() *Registry {
	return &Registry{byType: make(map[string]Registration)}
}

// DefaultRegistry returns the builtin plan registrations for httpexec and pdexec.
func DefaultRegistry() *Registry {
	r := NewRegistry()
	_ = r.Register(Registration{
		PlanType:    PlanHTTPSingleEndpointV1,
		ExecutorKey: "httpexec@builtin",
	})
	_ = r.Register(Registration{
		PlanType:         PlanPrefillDecodeV1,
		ExecutorKey:      "pdexec@builtin",
		SupportedEngines: []string{EngineMockPDV1},
		ReferenceOnlyNote: "mock-pd/v1 is a reference handoff dialect for tests; " +
			"it does not certify production engine compatibility",
	})
	return r
}

// Register installs a plan type. Duplicate plan types are rejected.
func (r *Registry) Register(reg Registration) error {
	if r == nil {
		return plugin.NewError(plugin.KindInternal, "nil_registry", "plan registry is nil")
	}
	if reg.PlanType == "" || reg.ExecutorKey == "" {
		return plugin.NewError(plugin.KindInvalidOutput, "incomplete_registration",
			"planType and executorKey are required")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.byType[reg.PlanType]; exists {
		return plugin.NewError(plugin.KindInvalidOutput, "duplicate_plan_type",
			fmt.Sprintf("plan type %q already registered", reg.PlanType))
	}
	cp := reg
	if len(reg.SupportedEngines) > 0 {
		cp.SupportedEngines = append([]string(nil), reg.SupportedEngines...)
	}
	r.byType[reg.PlanType] = cp
	return nil
}

// Require rejects unregistered plan types. This is the compiler / warmup hook:
// call it when a declaration or Pick result references a plan type.
func (r *Registry) Require(planType string) error {
	if planType == "" {
		return plugin.NewError(plugin.KindInvalidOutput, "missing_plan_type", "plan type required")
	}
	if r == nil {
		return plugin.NewError(plugin.KindUnavailable, "unregistered_plan_type",
			fmt.Sprintf("plan type %q has no registry", planType))
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if _, ok := r.byType[planType]; !ok {
		return plugin.NewError(plugin.KindUnavailable, "unregistered_plan_type",
			fmt.Sprintf("plan type %q is not registered; reject at compile or warmup", planType))
	}
	return nil
}

// Lookup returns the registration for a plan type.
func (r *Registry) Lookup(planType string) (Registration, bool) {
	if r == nil {
		return Registration{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	reg, ok := r.byType[planType]
	return reg, ok
}

// SupportsEngine reports whether the registered plan allows an engine dialect.
func (r *Registry) SupportsEngine(planType, engine string) bool {
	reg, ok := r.Lookup(planType)
	if !ok {
		return false
	}
	if len(reg.SupportedEngines) == 0 {
		return engine == ""
	}
	return slices.Contains(reg.SupportedEngines, engine)
}

// RequireEngine rejects unsupported handoff dialects for a registered plan.
func (r *Registry) RequireEngine(planType, engine string) error {
	if err := r.Require(planType); err != nil {
		return err
	}
	if !r.SupportsEngine(planType, engine) {
		return plugin.NewError(plugin.KindUnavailable, "unsupported_engine_protocol",
			fmt.Sprintf("plan %q does not support engine protocol %q", planType, engine))
	}
	return nil
}

// RegisterEngine attaches an additional engine protocol dialect to an already
// registered plan type so future engine plugins can extend a plan type without
// modifying Core's built-in allow-list.
func (r *Registry) RegisterEngine(planType, engine string) error {
	if r == nil {
		return plugin.NewError(plugin.KindInternal, "nil_registry", "plan registry is nil")
	}
	if planType == "" || engine == "" {
		return plugin.NewError(plugin.KindInvalidOutput, "incomplete_engine_registration",
			"planType and engine are required")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	reg, ok := r.byType[planType]
	if !ok {
		return plugin.NewError(plugin.KindUnavailable, "unregistered_plan_type",
			fmt.Sprintf("plan type %q is not registered", planType))
	}
	if !slices.Contains(reg.SupportedEngines, engine) {
		reg.SupportedEngines = append(reg.SupportedEngines, engine)
		r.byType[planType] = reg
	}
	return nil
}

// List returns a copy of all registered plan types.
func (r *Registry) List() []Registration {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Registration, 0, len(r.byType))
	for _, reg := range r.byType {
		cp := reg
		if len(reg.SupportedEngines) > 0 {
			cp.SupportedEngines = append([]string(nil), reg.SupportedEngines...)
		}
		out = append(out, cp)
	}
	return out
}
