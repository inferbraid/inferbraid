package credentials

import (
	"context"
	"errors"
	"fmt"
	"sync"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
)

const (
	RejectUnauthorized    = "unauthorized"
	RejectWrongGeneration = "wrong_generation"
	RejectPlanInactive    = "plan_not_authorized"
	RejectUnallocated     = "version_not_allocated"
	RejectScopeMismatch   = "scope_mismatch"
	RejectRevoked         = "revoked"
	RejectKeyUnavailable  = "key_unavailable"
	RejectUnavailable     = "unavailable"
)

// DeliveryIdentity is derived from trusted in-process identity in M1. I-02 can
// populate the same value from an authenticated mTLS principal.
type DeliveryIdentity struct {
	InstanceID   string
	ReleaseGroup string
}

type deliveryIdentityContextKey struct{}

// WithDeliveryIdentity binds trusted runtime identity to an in-process request.
func WithDeliveryIdentity(ctx context.Context, identity DeliveryIdentity) context.Context {
	return context.WithValue(ctx, deliveryIdentityContextKey{}, identity)
}

// DeliveryIdentityFromContext returns the trusted runtime identity.
func DeliveryIdentityFromContext(ctx context.Context) (DeliveryIdentity, bool) {
	identity, ok := ctx.Value(deliveryIdentityContextKey{}).(DeliveryIdentity)
	return identity, ok && identity.InstanceID != "" && identity.ReleaseGroup != ""
}

// PlanState identifies plans that may still need an immutable credential.
type PlanState string

const (
	PlanCandidate PlanState = "candidate"
	PlanCommitted PlanState = "committed"
	PlanUndrained PlanState = "undrained"
)

// AllocatedVersion binds a credential identity and its non-interchangeable scope.
type AllocatedVersion struct {
	VersionID string
	Scope     Scope
}

// PlanAllocation is the narrow C-02 integration hook. C-02 should allocate
// versions when a candidate is durably accepted and retain old allocations
// until its plan is drained.
type PlanAllocation struct {
	Identity          DeliveryIdentity
	SessionGeneration string
	PlanIdentity      string
	State             PlanState
	Versions          []AllocatedVersion
}

// AllocationAuthorizer validates the trusted session and plan allocation.
type AllocationAuthorizer interface {
	AuthorizeVersion(
		context.Context,
		DeliveryIdentity,
		string,
		string,
		string,
	) (Scope, error)
}

// RevocationChecker is the narrow revocation authority boundary.
type RevocationChecker interface {
	IsRevoked(context.Context, string, string, string) (bool, error)
}

// VersionOpener decrypts immutable material after authorization succeeds.
type VersionOpener interface {
	OpenVersion(context.Context, string) (*OpenedVersion, error)
}

// DeliveryService is independent of Admin and ControlSync transport wiring.
type DeliveryService struct {
	versions    VersionOpener
	allocations AllocationAuthorizer
	revocations RevocationChecker
}

// NewDeliveryService constructs the warmup-only delivery service.
func NewDeliveryService(
	versions VersionOpener,
	allocations AllocationAuthorizer,
	revocations RevocationChecker,
) *DeliveryService {
	return &DeliveryService{
		versions: versions, allocations: allocations, revocations: revocations,
	}
}

// GetVersions returns one result per requested version. Authorization and key
// failures are represented per version so one failure cannot widen another.
func (s *DeliveryService) GetVersions(
	ctx context.Context,
	request syncv1.GetVersionsRequest,
) (syncv1.GetVersionsResponse, error) {
	response := syncv1.GetVersionsResponse{
		Credentials: make([]syncv1.CredentialMaterial, 0, len(request.CredentialVersions)),
	}
	identity, trusted := DeliveryIdentityFromContext(ctx)
	for _, versionID := range request.CredentialVersions {
		result := syncv1.CredentialMaterial{VersionID: versionID}
		if !trusted || s.allocations == nil {
			reject(&result, RejectUnauthorized)
			response.Credentials = append(response.Credentials, result)
			continue
		}
		scope, err := s.allocations.AuthorizeVersion(
			ctx,
			identity,
			request.SessionGeneration,
			request.PlanIdentity,
			versionID,
		)
		if err != nil {
			reject(&result, allocationRejectCode(err))
			response.Credentials = append(response.Credentials, result)
			continue
		}
		if s.revocations != nil {
			revoked, err := s.revocations.IsRevoked(
				ctx,
				identity.ReleaseGroup,
				credentialKind,
				versionID,
			)
			if err != nil {
				reject(&result, RejectUnavailable)
				response.Credentials = append(response.Credentials, result)
				continue
			}
			if revoked {
				reject(&result, RejectRevoked)
				response.Credentials = append(response.Credentials, result)
				continue
			}
		}
		if s.versions == nil {
			reject(&result, RejectUnavailable)
			response.Credentials = append(response.Credentials, result)
			continue
		}
		opened, err := s.versions.OpenVersion(ctx, versionID)
		if err != nil {
			if errors.Is(err, ErrKeyUnavailable) {
				reject(&result, RejectKeyUnavailable)
			} else {
				reject(&result, RejectUnavailable)
			}
			response.Credentials = append(response.Credentials, result)
			continue
		}
		if opened.Scope != scope {
			opened.Destroy()
			reject(&result, RejectScopeMismatch)
			response.Credentials = append(response.Credentials, result)
			continue
		}
		result.Ciphertext = opened.Material()
		opened.Destroy()
		response.Credentials = append(response.Credentials, result)
	}
	return response, nil
}

func reject(result *syncv1.CredentialMaterial, code string) {
	result.Ciphertext = nil
	result.RejectCode = code
	result.RejectReason = code
}

type allocationError struct {
	code string
}

func (e *allocationError) Error() string { return "credentials: delivery rejected" }

func allocationRejectCode(err error) string {
	if target, ok := errors.AsType[*allocationError](err); ok {
		return target.code
	}
	return RejectUnauthorized
}

type sessionAllocation struct {
	generation string
	plans      map[string]allocatedPlan
}

type allocatedPlan struct {
	state    PlanState
	versions map[string]Scope
}

// MemoryBindings is the M1 in-process session/allocation implementation.
// Shared deployments can replace it with a C-02 authoritative adapter.
type MemoryBindings struct {
	mu       sync.RWMutex
	sessions map[DeliveryIdentity]*sessionAllocation
}

// NewMemoryBindings creates an empty binding registry.
func NewMemoryBindings() *MemoryBindings {
	return &MemoryBindings{sessions: make(map[DeliveryIdentity]*sessionAllocation)}
}

// BindSession replaces allocations when a new session generation connects.
func (b *MemoryBindings) BindSession(identity DeliveryIdentity, generation string) error {
	if identity.InstanceID == "" || identity.ReleaseGroup == "" || generation == "" {
		return fmt.Errorf("credentials: incomplete session binding")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	current := b.sessions[identity]
	if current != nil && current.generation == generation {
		return nil
	}
	b.sessions[identity] = &sessionAllocation{
		generation: generation,
		plans:      make(map[string]allocatedPlan),
	}
	return nil
}

// AllocatePlan binds only candidate, committed, or undrained plan versions to
// the exact current session generation.
func (b *MemoryBindings) AllocatePlan(allocation PlanAllocation) error {
	if allocation.PlanIdentity == "" || !validPlanState(allocation.State) {
		return fmt.Errorf("credentials: invalid plan allocation")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	session := b.sessions[allocation.Identity]
	if session == nil {
		return fmt.Errorf("credentials: session is not bound")
	}
	if session.generation != allocation.SessionGeneration {
		return fmt.Errorf("credentials: session generation changed")
	}
	versions := make(map[string]Scope, len(allocation.Versions))
	for _, version := range allocation.Versions {
		if version.VersionID == "" || !validScope(version.Scope) {
			return fmt.Errorf("credentials: invalid allocated version")
		}
		versions[version.VersionID] = version.Scope
	}
	session.plans[allocation.PlanIdentity] = allocatedPlan{
		state: allocation.State, versions: versions,
	}
	return nil
}

// SetPlanState updates lifecycle state without changing the allocated versions.
func (b *MemoryBindings) SetPlanState(
	identity DeliveryIdentity,
	generation, planIdentity string,
	state PlanState,
) error {
	if !validPlanState(state) {
		return fmt.Errorf("credentials: invalid plan state")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	session := b.sessions[identity]
	if session == nil || session.generation != generation {
		return &allocationError{code: RejectWrongGeneration}
	}
	plan, ok := session.plans[planIdentity]
	if !ok {
		return &allocationError{code: RejectPlanInactive}
	}
	plan.state = state
	session.plans[planIdentity] = plan
	return nil
}

// RetirePlan removes an allocation only after C-02 proves the plan drained.
func (b *MemoryBindings) RetirePlan(
	identity DeliveryIdentity,
	generation, planIdentity string,
) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	session := b.sessions[identity]
	if session == nil || session.generation != generation {
		return &allocationError{code: RejectWrongGeneration}
	}
	delete(session.plans, planIdentity)
	return nil
}

// AuthorizeVersion implements AllocationAuthorizer.
func (b *MemoryBindings) AuthorizeVersion(
	_ context.Context,
	identity DeliveryIdentity,
	generation, planIdentity, versionID string,
) (Scope, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	session := b.sessions[identity]
	if session == nil {
		return "", &allocationError{code: RejectUnauthorized}
	}
	if session.generation != generation {
		return "", &allocationError{code: RejectWrongGeneration}
	}
	plan, ok := session.plans[planIdentity]
	if !ok || !validPlanState(plan.state) {
		return "", &allocationError{code: RejectPlanInactive}
	}
	scope, ok := plan.versions[versionID]
	if !ok {
		return "", &allocationError{code: RejectUnallocated}
	}
	return scope, nil
}

func validPlanState(state PlanState) bool {
	switch state {
	case PlanCandidate, PlanCommitted, PlanUndrained:
		return true
	default:
		return false
	}
}

func validScope(scope Scope) bool {
	return scope == ScopeAPIVerification || scope == ScopeUpstreamOutbound
}

var _ AllocationAuthorizer = (*MemoryBindings)(nil)
