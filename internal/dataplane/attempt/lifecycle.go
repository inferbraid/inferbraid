package attempt

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

var (
	// ErrLeaseLost stops inference when exclusive use cannot be confirmed.
	ErrLeaseLost = errors.New("attempt: lease no longer confirmed")
	// ErrUnauthorizedFallback prevents a fallback from widening authorization.
	ErrUnauthorizedFallback = errors.New("attempt: fallback target is not authorized")
	// ErrLeaseRejected is a business rejection from an admission stage.
	ErrLeaseRejected = errors.New("attempt: admission rejected")
	// ErrLeaseCapacity is a capacity rejection from an admission stage.
	ErrLeaseCapacity = errors.New("attempt: admission capacity exhausted")
	// ErrDuplicateLease prevents two stage handles from owning one lease.
	ErrDuplicateLease = errors.New("attempt: duplicate lease handle")
	// ErrLeaseScope means a plugin returned a lease for the wrong stage scope.
	ErrLeaseScope = errors.New("attempt: invalid lease scope")
)

// Clock is the time source for hard lease expiry.
type Clock interface {
	Now() time.Time
	After(time.Duration) <-chan time.Time
}

// LeaseOwner is the pinned plugin implementation that owns lease cleanup.
type LeaseOwner interface {
	RenewLease(context.Context, plugin.Lease, string) (plugin.Lease, error)
	ReleaseLease(context.Context, plugin.Lease, string) error
	OnFinish(context.Context, plugin.Lease, plugin.FinishReason) error
}

// AcquireLease invokes one side-effecting stage with a stable idempotency key.
type AcquireLease func(context.Context, string) (plugin.AdmitResult, error)

// Authorization is the immutable candidate set established after authentication
// and route authorization. Endpoint values are their required generations.
type Authorization struct {
	Endpoints map[string]map[string]string
}

type leaseHandle struct {
	lease         plugin.Lease
	owner         LeaseOwner
	pluginVersion string
	mountID       string
	baseKey       string
	expiryID      uint64
	renewRound    uint64
}

type admissionOutcome struct {
	done bool
	err  error
}

// Coordinator owns request-, pool-, and attempt-scoped leases for one logical
// request. It is an additive hook for the I-02 request wiring.
type Coordinator struct {
	mu sync.Mutex

	ctx       context.Context
	cancel    context.CancelFunc
	requestID string
	clock     Clock
	reserve   time.Duration
	auth      Authorization

	requestOutcomes map[string]admissionOutcome
	requestLeases   []*leaseHandle
	poolID          string
	poolLeases      []*leaseHandle
	endpointID      string
	endpointGen     string
	endpointLeases  []*leaseHandle
	leaseIDs        map[string]*leaseHandle
	currentOwners   map[string]LeaseOwner
	maintainOnce    sync.Once
	maintainCtx     context.Context
	stopMaintain    context.CancelCauseFunc
	maintainWG      sync.WaitGroup
	renewing        bool
	finished        bool
}

// NewCoordinator creates a request lifecycle pinned to an authorized snapshot.
func NewCoordinator(
	parent context.Context,
	requestID string,
	clock Clock,
	authorization Authorization,
) *Coordinator {
	if parent == nil {
		parent = context.Background()
	}
	if clock == nil {
		clock = wallClock{}
	}
	window, _ := parent.Value(windowKey{}).(sendWindow)
	ctx, cancel := context.WithCancel(parent)
	return &Coordinator{
		ctx: ctx, cancel: cancel, requestID: requestID, clock: clock, reserve: window.reserve,
		auth: authorization, requestOutcomes: make(map[string]admissionOutcome),
		leaseIDs:      make(map[string]*leaseHandle),
		currentOwners: make(map[string]LeaseOwner),
	}
}

// Context is canceled when the request ends or any associated hard lease expires.
func (c *Coordinator) Context() context.Context { return c.ctx }

// Maintain starts bounded renewal work and returns the attempt context that is
// canceled when a lease cannot be kept alive. Calling it more than once returns
// the same context.
func (c *Coordinator) Maintain(parent context.Context) context.Context {
	if parent == nil {
		parent = context.Background()
	}
	c.maintainOnce.Do(func() {
		ctx, cancel := context.WithCancelCause(parent)
		// A failed renewal or hard expiry stops both merged and split attempts.
		// Let parent cancellation carry its own cause (e.g. revocation).
		stop := context.AfterFunc(c.ctx, func() {
			if parent.Err() == nil {
				cancel(ErrLeaseLost)
			}
		})
		if c.reserve > 0 {
			ctx = WithSendWindow(ctx, c.reserve, func() bool { return CanSend(parent) && c.ctx.Err() == nil && !c.HasExpiredLease() })
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.maintainCtx = ctx
		if c.finished {
			stop()
			cancel(nil)
			return
		}
		c.stopMaintain = func(cause error) {
			stop()
			cancel(cause)
		}
		c.startRenewalsLocked()
	})
	return c.maintainCtx
}

// HasExpiredLease includes the stop reserve for split requests.
func (c *Coordinator) HasExpiredLease() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock.Now().Add(c.reserve)
	for _, handle := range c.leaseIDs {
		if (c.reserve > 0 || !handle.lease.ExpiresAt.IsZero()) && !handle.lease.ExpiresAt.After(now) {
			return true
		}
	}
	return false
}

// The first lease can arrive after Maintain, for example on failover.
// Serialize startup with Finish so no goroutine is added after the join.
func (c *Coordinator) startRenewalsLocked() {
	if c.renewing || c.finished || c.stopMaintain == nil || len(c.leaseIDs) == 0 {
		return
	}
	c.renewing = true
	c.maintainWG.Go(func() { c.runRenewals(c.maintainCtx) })
}

func (c *Coordinator) runRenewals(ctx context.Context) {
	// Leases may be issued with sub-second expiries; renew often enough to
	// extend them before the hard expiry cancels the associated stream.
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.ctx.Done():
			return
		case <-ticker.C:
			c.renewDue(ctx)
		}
	}
}

func (c *Coordinator) renewDue(ctx context.Context) {
	c.mu.Lock()
	type due struct {
		id    string
		round uint64
	}
	var renewals []due
	now := c.clock.Now()
	for id, handle := range c.leaseIDs {
		if handle.lease.ExpiresAt.IsZero() {
			continue
		}
		if until := handle.lease.ExpiresAt.Sub(now); until > c.reserve && until <= 2*time.Second+c.reserve {
			handle.renewRound++
			renewals = append(renewals, due{id: id, round: handle.renewRound})
		}
	}
	c.mu.Unlock()
	for _, item := range renewals {
		if err := c.Renew(ctx, item.id, item.round); err != nil {
			c.cancel()
			return
		}
	}
}

// RequestAdmitted reports whether this logical request already ran the mount.
func (c *Coordinator) RequestAdmitted(mountID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	outcome, exists := c.requestOutcomes[mountID]
	return exists && outcome.done
}

// RequestAdmit invokes each request-admission mount at most once.
func (c *Coordinator) RequestAdmit(
	ctx context.Context,
	mountID, pluginVersion string,
	owner LeaseOwner,
	acquire AcquireLease,
) error {
	c.mu.Lock()
	if outcome, exists := c.requestOutcomes[mountID]; exists && outcome.done {
		c.mu.Unlock()
		return outcome.err
	}
	// The plugin call remains serialized so concurrent callers cannot duplicate
	// a once-per-logical-request side effect.
	key := c.requestID + "/request-admit/" + mountID + "/acquire"
	result, err := acquire(ctx, key)
	if err == nil {
		err = c.recordResultLocked(
			result, plugin.LeaseScopeRequest, mountID, pluginVersion, owner, key,
			&c.requestLeases,
		)
	}
	c.requestOutcomes[mountID] = admissionOutcome{done: true, err: err}
	c.mu.Unlock()
	return err
}

// EnterPool retains same-pool leases and releases attempt then pool resources
// before acquiring a cross-pool lease.
func (c *Coordinator) EnterPool(
	ctx context.Context,
	poolID, mountID, pluginVersion string,
	owner LeaseOwner,
	acquire AcquireLease,
) error {
	if !c.authorizedPool(poolID) {
		return ErrUnauthorizedFallback
	}

	var released []*leaseHandle
	c.mu.Lock()
	if c.poolID != "" && c.poolID != poolID {
		released = append(released, c.detachEndpointLocked()...)
		released = append(released, c.detachPoolLocked()...)
	}
	if c.poolID == poolID && handleByMount(c.poolLeases, mountID) != nil {
		c.mu.Unlock()
		return nil
	}
	c.mu.Unlock()
	if err := releaseHandles(ctx, released, plugin.FinishReasonSwitched); err != nil {
		return err
	}

	key := c.requestID + "/pool-admit/" + poolID + "/" + mountID + "/acquire"
	result, err := acquire(ctx, key)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.poolID != "" && c.poolID != poolID {
		return fmt.Errorf("attempt: pool changed during admission")
	}
	c.poolID = poolID
	return c.recordResultLocked(
		result, plugin.LeaseScopePool, mountID, pluginVersion, owner, key,
		&c.poolLeases,
	)
}

// ReserveEndpoint preserves pool leases, releases the prior endpoint
// reservation on reselect, and validates identity before plugin invocation.
func (c *Coordinator) ReserveEndpoint(
	ctx context.Context,
	poolID, endpointID, generation, attemptID, mountID, pluginVersion string,
	owner LeaseOwner,
	acquire AcquireLease,
) error {
	if !c.authorizedEndpoint(poolID, endpointID, generation) {
		return ErrUnauthorizedFallback
	}
	c.mu.Lock()
	if c.poolID != poolID {
		c.mu.Unlock()
		return ErrUnauthorizedFallback
	}
	if c.endpointID == endpointID && c.endpointGen == generation &&
		handleByMount(c.endpointLeases, mountID) != nil {
		c.mu.Unlock()
		return nil
	}
	var released []*leaseHandle
	if c.endpointID != "" &&
		(c.endpointID != endpointID || c.endpointGen != generation) {
		released = c.detachEndpointLocked()
	}
	c.mu.Unlock()
	if err := releaseHandles(ctx, released, plugin.FinishReasonSwitched); err != nil {
		return err
	}

	key := c.requestID + "/attempt/" + attemptID + "/post-schedule/" +
		endpointID + "/" + mountID + "/acquire"
	result, err := acquire(ctx, key)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.poolID != poolID {
		return ErrUnauthorizedFallback
	}
	c.endpointID, c.endpointGen = endpointID, generation
	return c.recordResultLocked(
		result, plugin.LeaseScopeEndpoint, mountID, pluginVersion, owner, key,
		&c.endpointLeases,
	)
}

// Renew uses the pinned owner and a distinct stable key for each renewal round.
func (c *Coordinator) Renew(ctx context.Context, leaseID string, round uint64) error {
	c.mu.Lock()
	handle := c.leaseIDs[leaseID]
	if handle == nil {
		c.mu.Unlock()
		return fmt.Errorf("attempt: lease %q is not tracked", leaseID)
	}
	lease, owner := handle.lease, handle.owner
	if c.reserve > 0 && (c.ctx.Err() != nil || !c.clock.Now().Add(c.reserve).Before(lease.ExpiresAt)) {
		c.cancel()
		c.mu.Unlock()
		return ErrLeaseLost
	}
	key := handle.baseKey + "/renew/" + strconv.FormatUint(round, 10)
	c.mu.Unlock()

	renewed, err := owner.RenewLease(ctx, lease, key)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.leaseIDs[leaseID] != handle {
		return nil
	}
	if err == nil && (renewed.ID != lease.ID || renewed.Scope != lease.Scope || renewed.ResourceID != lease.ResourceID) {
		err = ErrLeaseScope
	}
	if err != nil {
		if c.reserve > 0 {
			c.cancel()
		}
		return err
	}

	if c.reserve > 0 && (ctx.Err() != nil || c.ctx.Err() != nil || !c.clock.Now().Add(c.reserve).Before(lease.ExpiresAt) ||
		renewed.IdempotencyKey != lease.IdempotencyKey || !renewed.ExpiresAt.After(lease.ExpiresAt) || !handle.lease.ExpiresAt.Equal(lease.ExpiresAt)) {
		c.cancel()
		return ErrLeaseLost
	}
	handle.lease = renewed
	c.scheduleExpiryLocked(handle)
	return nil
}

// FinishAttempt releases endpoint reservations without releasing the pool.
func (c *Coordinator) FinishAttempt(ctx context.Context, reason plugin.FinishReason) error {
	c.mu.Lock()
	handles := c.detachEndpointLocked()
	c.mu.Unlock()
	return releaseHandles(ctx, handles, reason)
}

// Finish releases endpoint, pool, and request leases in reverse acquisition order.
func (c *Coordinator) Finish(ctx context.Context, reason plugin.FinishReason) error {
	c.mu.Lock()
	stop := c.stopMaintain
	c.finished = true
	c.mu.Unlock()
	if stop != nil {
		stop(nil)
	}
	c.maintainWG.Wait()
	c.mu.Lock()
	handles := append(c.detachEndpointLocked(), c.detachPoolLocked()...)
	for _, handle := range slices.Backward(c.requestLeases) {
		handles = append(handles, handle)
		c.detachLeaseLocked(handle)
	}
	c.requestLeases = nil
	c.mu.Unlock()
	err := releaseHandles(ctx, handles, reason)
	c.cancel()
	return err
}

// SetCurrentOwner records runtime replacement without changing pinned handles.
// It is the integration hook used by I-02 plugin-runtime rotation.
func (c *Coordinator) SetCurrentOwner(mountID, _ string, owner LeaseOwner) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.currentOwners[mountID] = owner
}

func (c *Coordinator) recordResultLocked(
	result plugin.AdmitResult,
	scope plugin.LeaseScope,
	mountID, pluginVersion string,
	owner LeaseOwner,
	key string,
	target *[]*leaseHandle,
) error {
	if result.Lease != nil {
		lease := *result.Lease
		if owner == nil || lease.ID == "" || lease.Scope != scope {
			return ErrLeaseScope
		}
		if _, exists := c.leaseIDs[lease.ID]; exists {
			return ErrDuplicateLease
		}
		handle := &leaseHandle{
			lease: lease, owner: owner, pluginVersion: pluginVersion,
			mountID: mountID, baseKey: key,
		}
		*target = append(*target, handle)
		c.leaseIDs[lease.ID] = handle
		c.scheduleExpiryLocked(handle)
		c.startRenewalsLocked()
	}
	switch {
	case result.NoCapacity:
		return ErrLeaseCapacity
	case result.Rejected:
		return ErrLeaseRejected
	default:
		return nil
	}
}

func (c *Coordinator) scheduleExpiryLocked(handle *leaseHandle) {
	handle.expiryID++
	id := handle.expiryID
	if handle.lease.ExpiresAt.IsZero() && c.reserve == 0 {
		return
	}
	delay := handle.lease.ExpiresAt.Sub(c.clock.Now().Add(c.reserve))
	if delay <= 0 {
		c.cancel()
		return
	}
	leaseID := handle.lease.ID
	deadline := c.clock.After(delay)
	go func() {
		select {
		case <-c.ctx.Done():
			return
		case <-deadline:
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.leaseIDs[leaseID] == handle && handle.expiryID == id {
			c.cancel()
		}
	}()
}

func (c *Coordinator) detachEndpointLocked() []*leaseHandle {
	var handles []*leaseHandle
	for _, handle := range slices.Backward(c.endpointLeases) {
		handles = append(handles, handle)
		c.detachLeaseLocked(handle)
	}
	c.endpointLeases = nil
	c.endpointID, c.endpointGen = "", ""
	return handles
}

func (c *Coordinator) detachPoolLocked() []*leaseHandle {
	var handles []*leaseHandle
	for _, handle := range slices.Backward(c.poolLeases) {
		handles = append(handles, handle)
		c.detachLeaseLocked(handle)
	}
	c.poolLeases = nil
	c.poolID = ""
	return handles
}

func (c *Coordinator) detachLeaseLocked(handle *leaseHandle) {
	handle.expiryID++
	delete(c.leaseIDs, handle.lease.ID)
}

func (c *Coordinator) authorizedPool(poolID string) bool {
	if c.auth.Endpoints == nil {
		return false
	}
	_, exists := c.auth.Endpoints[poolID]
	return exists
}

func (c *Coordinator) authorizedEndpoint(poolID, endpointID, generation string) bool {
	endpoints, exists := c.auth.Endpoints[poolID]
	if !exists {
		return false
	}
	return endpoints[endpointID] == generation && generation != ""
}

func handleByMount(handles []*leaseHandle, mountID string) *leaseHandle {
	for _, handle := range handles {
		if handle.mountID == mountID {
			return handle
		}
	}
	return nil
}

func releaseHandles(
	ctx context.Context,
	handles []*leaseHandle,
	reason plugin.FinishReason,
) error {
	var result error
	for _, handle := range handles {
		result = errors.Join(
			result,
			handle.owner.ReleaseLease(ctx, handle.lease, handle.baseKey+"/release"),
			handle.owner.OnFinish(ctx, handle.lease, reason),
		)
	}
	return result
}

type wallClock struct{}

func (wallClock) Now() time.Time                                { return time.Now() }
func (wallClock) After(duration time.Duration) <-chan time.Time { return time.After(duration) }
