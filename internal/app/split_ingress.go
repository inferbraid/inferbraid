package app

import (
	"context"
	"sync"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/attempt"
	"github.com/inferbraid/inferbraid/internal/dataplane/callerkeys"
	dprev "github.com/inferbraid/inferbraid/internal/dataplane/revocations"
)

// Experimental local budgets, not a measured bound on backend termination.
const (
	splitClockError    = 200 * time.Millisecond
	splitStopBudget    = 2 * time.Second
	splitReserve       = splitClockError + splitStopBudget
	splitMaxConcurrent = 64
	splitTimerLead     = 25 * time.Millisecond
)

// A lost ingress lease stops new pins. Only a continuous chain of
// authoritative revocation refreshes can keep existing streams alive.
type splitIngress struct {
	mu             sync.Mutex
	view           *dprev.View
	grant          syncv1.AdmissionGranted
	until          time.Time
	floor          uint64
	sendGeneration uint64
	timerLead      time.Duration
	session        string
	streams        coverage
	keys           coverage
	keyGeneration  uint64
}

// coverage is protected by splitIngress.mu. Each gap permanently closes
// the prior context even if its expiry timer has not yet run.
type coverage struct {
	ctx      context.Context
	cancel   context.CancelFunc
	deadline time.Time
	timer    *time.Timer
}

func (c *coverage) close() {
	if c.timer != nil {
		c.timer.Stop()
	}
	if c.cancel != nil {
		c.cancel()
	}
	c.deadline = time.Time{}
}

func (c *coverage) renew(mu *sync.Mutex, until time.Time, reserve time.Duration) {
	deadline := until.Add(-reserve)
	now := time.Now()
	if !now.Before(deadline) {
		return
	}
	if !now.Before(c.deadline) {
		c.close()
		c.ctx, c.cancel = context.WithCancel(context.Background())
	}
	if !deadline.After(c.deadline) {
		return
	}
	c.deadline = deadline
	if c.timer != nil {
		c.timer.Reset(time.Until(deadline))
		return
	}
	c.timer = time.AfterFunc(time.Until(deadline), func() {
		mu.Lock()
		defer mu.Unlock()
		if !time.Now().Before(c.deadline) {
			c.close()
		}
	})
}

func (g *splitIngress) update(p *admissionProof, started time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if p == nil || p.Watermark == nil || *p.Watermark < g.floor {
		g.until = time.Time{}
		g.sendGeneration++
		return
	}
	// A queued or unsent request cannot resume after an admission gap.
	if p.Grant != g.grant || !time.Now().Before(g.until) || *p.Watermark > g.view.Watermark() {
		g.sendGeneration++
	}
	g.floor = *p.Watermark
	g.grant = p.Grant
	g.until = started.Add(30 * time.Second)
}

func (g *splitIngress) allowed(grant syncv1.AdmissionGranted) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return grant == g.grant && g.validLocked()
}

func (g *splitIngress) validLocked() bool {
	now := time.Now()
	return now.Before(g.until) && now.Before(g.streams.deadline) &&
		g.view.FreshForSession(g.grant.SessionGeneration) && g.view.Watermark() >= g.floor
}

func (g *splitIngress) renewStreams() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.view.Watermark() < g.floor {
		return
	}
	if session := g.view.Session(); session != g.session {
		g.streams.close()
		g.session = session
	}
	g.streams.renew(&g.mu, g.view.ValidUntil(), splitReserve+g.timerLead)
}

// Only a successful ordered CallerKey check renews this independent window.
// A changed generation invalidates all uses of the previous key set.
func (g *splitIngress) updateKeys(generation uint64, until time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if generation != g.keyGeneration || until.IsZero() {
		g.keys.close()
		g.keyGeneration = generation
	}
	if generation != 0 {
		g.keys.renew(&g.mu, until, splitReserve+g.timerLead)
	}
}

func (g *splitIngress) track(parent context.Context) (request context.Context, finish func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	ctx, stopRequest := context.WithCancelCause(parent)
	cancel := func() { stopRequest(attempt.ErrAuthorizationExpired) }
	if !g.validLocked() {
		cancel()
		return ctx, cancel
	}
	epoch, sendGeneration := g.streams.ctx, g.sendGeneration
	reserve := splitReserve + g.timerLead
	stop := context.AfterFunc(epoch, cancel)
	var keyEpoch context.Context
	var keyDeadline time.Time
	var stopKey func() bool
	var expiry *time.Timer
	tracked := callerkeys.WithUse(ctx, func(generation uint64, expires time.Time) bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		if ctx.Err() != nil || generation != g.keyGeneration || !time.Now().Before(g.keys.deadline) {
			return false
		}
		if keyEpoch == nil {
			keyEpoch = g.keys.ctx
			stopKey = context.AfterFunc(keyEpoch, cancel)
		}
		if !expires.IsZero() && (keyDeadline.IsZero() || expires.Add(-reserve).Before(keyDeadline)) {
			keyDeadline = expires.Add(-reserve)
			if expiry != nil {
				expiry.Stop()
			}
			expiry = time.AfterFunc(time.Until(keyDeadline), cancel)
		}
		return keyEpoch == g.keys.ctx && (keyDeadline.IsZero() || time.Now().Before(keyDeadline))
	})
	guarded := attempt.WithSendWindow(tracked, reserve, func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return epoch == g.streams.ctx && sendGeneration == g.sendGeneration && g.validLocked() &&
			(keyEpoch == nil || (keyEpoch == g.keys.ctx && time.Now().Before(g.keys.deadline) && (keyDeadline.IsZero() || time.Now().Before(keyDeadline))))
	})
	return guarded, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		stop()
		if stopKey != nil {
			stopKey()
		}
		if expiry != nil {
			expiry.Stop()
		}
		stopRequest(nil)
	}
}
