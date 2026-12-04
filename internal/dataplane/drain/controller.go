// Package drain implements data-plane admission barriers, in-flight tracking,
// and force-cancel accounting for planned withdrawals (R-01).
package drain

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

// Phase is the local instance drain phase.
const (
	PhaseReady       = "Ready"
	PhaseWithdrawing = "Withdrawing"
	PhaseDraining    = "Draining"
	PhaseDrained     = "Drained"
)

// ExitClass distinguishes lossless completion from non-proof exits.
const (
	ExitLossless    = "lossless"
	ExitForceCancel = "force_cancel"
	ExitSIGTERM     = "sigterm"
	ExitControlLost = "control_plane_disconnect"
	ExitIsolated    = "isolated"
	ExitUnknown     = "unknown"
)

var (
	// ErrBarrier rejects new requests after withdrawal handoff.
	ErrBarrier = errors.New("drain: admission barrier active")
	// ErrNotReady rejects Begin before the controller is ready.
	ErrNotReady = errors.New("drain: instance not ready for admission")
)

// RequestClass tracks what keeps an instance from reporting InstanceDrained.
const (
	ClassQueued   = "queued"
	ClassRunning  = "running"
	ClassResponse = "response_unfinished"
	ClassCleanup  = "cleanup"
)

// Controller serializes admission with in-flight accounting.
type Controller struct {
	mu sync.Mutex

	phase            string
	withdrawalID     string
	barrier          atomic.Bool
	queued           int64
	running          int64
	responseOpen     int64
	cleanup          int64
	forceCancelCount atomic.Int64
	exitClass        string
	drainedOnce      bool
	listeners        map[string]*ListenerBarrier

	onDraining func(withdrawalID string)
	onDrained  func(withdrawalID string, forceCancel int64)
}

// New constructs a ready drain controller.
func New() *Controller {
	return &Controller{
		phase:     PhaseReady,
		listeners: make(map[string]*ListenerBarrier),
	}
}

// SetHooks registers drain progress callbacks for sync reporting.
func (c *Controller) SetHooks(onDraining func(string), onDrained func(string, int64)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onDraining = onDraining
	c.onDrained = onDrained
}

// Phase returns the local drain phase.
func (c *Controller) Phase() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.phase
}

// WithdrawalID returns the active withdrawal identity, if any.
func (c *Controller) WithdrawalID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.withdrawalID
}

// ForceCancelCount returns cancellations performed after the drain budget.
func (c *Controller) ForceCancelCount() int64 {
	return c.forceCancelCount.Load()
}

// ExitClass returns how the instance exited the gate.
func (c *Controller) ExitClass() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.exitClass == "" {
		return ExitUnknown
	}
	return c.exitClass
}

// LosslessComplete is true only for handoff drains that finished without force cancel.
func (c *Controller) LosslessComplete() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.phase == PhaseDrained &&
		c.exitClass == ExitLossless &&
		c.forceCancelCount.Load() == 0
}

// BarrierActive reports whether new requests must be rejected.
func (c *Controller) BarrierActive() bool {
	return c.barrier.Load()
}

// InFlight returns the sum of queued, running, unfinished responses, and cleanup.
func (c *Controller) InFlight() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.queued + c.running + c.responseOpen + c.cleanup
}

// Snapshot is a point-in-time drain view.
type Snapshot struct {
	Phase            string
	WithdrawalID     string
	Barrier          bool
	Queued           int64
	Running          int64
	ResponseOpen     int64
	Cleanup          int64
	ForceCancelCount int64
	ExitClass        string
	Lossless         bool
}

// Snapshot returns counters for Admin / tests.
func (c *Controller) Snapshot() Snapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	force := c.forceCancelCount.Load()
	exit := c.exitClass
	if exit == "" {
		exit = ExitUnknown
	}
	return Snapshot{
		Phase:            c.phase,
		WithdrawalID:     c.withdrawalID,
		Barrier:          c.barrier.Load(),
		Queued:           c.queued,
		Running:          c.running,
		ResponseOpen:     c.responseOpen,
		Cleanup:          c.cleanup,
		ForceCancelCount: force,
		ExitClass:        exit,
		Lossless:         c.phase == PhaseDrained && exit == ExitLossless && force == 0,
	}
}

// Listener returns a barrier shared by one listener. New listeners inherit the
// current barrier state so they never accept new traffic while withdrawing.
func (c *Controller) Listener(name string) *ListenerBarrier {
	c.mu.Lock()
	defer c.mu.Unlock()
	if name == "" {
		name = "default"
	}
	if existing, ok := c.listeners[name]; ok {
		return existing
	}
	lb := &ListenerBarrier{controller: c, name: name}
	c.listeners[name] = lb
	return lb
}

// BeginAdmission admits a new logical request only when the barrier is down.
func (c *Controller) BeginAdmission() (Admission, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.barrier.Load() || c.phase == PhaseDraining || c.phase == PhaseDrained || c.phase == PhaseWithdrawing {
		return Admission{}, ErrBarrier
	}
	if c.phase != PhaseReady {
		return Admission{}, ErrNotReady
	}
	c.queued++
	return Admission{controller: c, class: ClassQueued, live: true}, nil
}

// StartWithdraw marks local withdrawing before the barrier is raised by handoff.
func (c *Controller) StartWithdraw(withdrawalID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.phase != PhaseReady {
		return
	}
	c.phase = PhaseWithdrawing
	c.withdrawalID = withdrawalID
}

// ActivateBarrier raises the L7 barrier and reports Draining. Called after
// handoff confirmation / Drain command.
func (c *Controller) ActivateBarrier(withdrawalID string) {
	c.mu.Lock()
	onDraining := c.onDraining
	c.barrier.Store(true)
	if withdrawalID != "" {
		c.withdrawalID = withdrawalID
	}
	c.phase = PhaseDraining
	c.mu.Unlock()
	if onDraining != nil {
		onDraining(c.WithdrawalID())
	}
	c.maybeDrained()
}

// MarkExit records a non-lossless exit class such as SIGTERM or control loss.
// These never count as lossless proof even if in-flight later reaches zero.
func (c *Controller) MarkExit(class string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch class {
	case ExitSIGTERM, ExitControlLost, ExitIsolated, ExitForceCancel:
		c.exitClass = class
		c.barrier.Store(true)
		if c.phase == PhaseReady || c.phase == PhaseWithdrawing {
			c.phase = PhaseDraining
		}
	}
}

// ForceCancelOverBudget cancels remaining in-flight work after the drain budget
// and counts each cancellation separately from lossless completion.
func (c *Controller) ForceCancelOverBudget(cancel context.CancelFunc, count int64) {
	if count <= 0 {
		count = 1
	}
	c.forceCancelCount.Add(count)
	c.MarkExit(ExitForceCancel)
	if cancel != nil {
		cancel()
	}
}

func (c *Controller) transition(from, to Class) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.decLocked(from)
	c.incLocked(to)
}

func (c *Controller) finish(class Class) {
	c.mu.Lock()
	c.decLocked(class)
	c.mu.Unlock()
	c.maybeDrained()
}

func (c *Controller) incLocked(class Class) {
	switch class {
	case ClassQueued:
		c.queued++
	case ClassRunning:
		c.running++
	case ClassResponse:
		c.responseOpen++
	case ClassCleanup:
		c.cleanup++
	}
}

func (c *Controller) decLocked(class Class) {
	switch class {
	case ClassQueued:
		if c.queued > 0 {
			c.queued--
		}
	case ClassRunning:
		if c.running > 0 {
			c.running--
		}
	case ClassResponse:
		if c.responseOpen > 0 {
			c.responseOpen--
		}
	case ClassCleanup:
		if c.cleanup > 0 {
			c.cleanup--
		}
	}
}

func (c *Controller) maybeDrained() {
	c.mu.Lock()
	if !c.barrier.Load() || c.phase != PhaseDraining {
		c.mu.Unlock()
		return
	}
	if c.queued+c.running+c.responseOpen+c.cleanup != 0 {
		c.mu.Unlock()
		return
	}
	if c.drainedOnce {
		c.mu.Unlock()
		return
	}
	c.drainedOnce = true
	c.phase = PhaseDrained
	if c.exitClass == "" {
		c.exitClass = ExitLossless
	}
	withdrawalID := c.withdrawalID
	force := c.forceCancelCount.Load()
	onDrained := c.onDrained
	c.mu.Unlock()
	if onDrained != nil {
		onDrained(withdrawalID, force)
	}
}

// WaitInFlight blocks until in-flight reaches zero or ctx ends.
func (c *Controller) WaitInFlight(ctx context.Context, poll time.Duration) error {
	if poll <= 0 {
		poll = 5 * time.Millisecond
	}
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		if c.InFlight() == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// Admission is one accepted logical request tracked until Finish.
type Admission struct {
	controller *Controller
	class      Class
	live       bool
}

// Promote moves the request into a later accounting class.
func (a *Admission) Promote(next Class) {
	if a == nil || !a.live || a.controller == nil || next == a.class {
		return
	}
	a.controller.transition(a.class, next)
	a.class = next
}

// Finish releases the admission slot.
func (a *Admission) Finish() {
	if a == nil || !a.live || a.controller == nil {
		return
	}
	a.live = false
	a.controller.finish(a.class)
}

// Class is the current accounting class.
type Class = string
