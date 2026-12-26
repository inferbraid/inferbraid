package app

import (
	"context"
	"sync"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	dprev "github.com/inferbraid/inferbraid/internal/dataplane/revocations"
)

// A lost ingress lease stops new pins. Only a continuous chain of
// authoritative revocation refreshes can keep existing streams alive.
type splitIngress struct {
	mu       sync.Mutex
	view     *dprev.View
	grant    syncv1.AdmissionGranted
	until    time.Time
	floor    uint64
	streams  context.Context
	cancel   context.CancelFunc
	deadline time.Time
	timer    *time.Timer
}

func (g *splitIngress) update(p *admissionProof, started time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.until = time.Time{}
	if p == nil || p.Watermark == nil || *p.Watermark < g.floor {
		return
	}
	g.floor = *p.Watermark
	g.grant = p.Grant
	g.until = started.Add(30 * time.Second)
}

func (g *splitIngress) allowed(grant syncv1.AdmissionGranted) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return grant == g.grant && time.Now().Before(g.until) && time.Now().Before(g.deadline) &&
		g.view.FreshForSession(grant.SessionGeneration) && g.view.Watermark() >= g.floor
}

func (g *splitIngress) renewStreams() {
	g.mu.Lock()
	defer g.mu.Unlock()
	until := g.view.ValidUntil()
	now := time.Now()
	if !now.Before(until) || g.view.Watermark() < g.floor {
		return
	}
	if !now.Before(g.deadline) {
		if g.cancel != nil {
			g.cancel()
		}
		g.streams, g.cancel = context.WithCancel(context.Background())
	}
	g.deadline = until
	if g.timer != nil {
		g.timer.Stop()
	}
	g.timer = time.AfterFunc(time.Until(until), func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if !time.Now().Before(g.deadline) {
			g.cancel()
		}
	})
}

func (g *splitIngress) track(parent context.Context) (context.Context, func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	ctx, cancel := context.WithCancel(parent)
	if g.streams == nil || !time.Now().Before(g.deadline) {
		cancel()
		return ctx, cancel
	}
	stop := context.AfterFunc(g.streams, cancel)
	return ctx, func() { stop(); cancel() }
}
