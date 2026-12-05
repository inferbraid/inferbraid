// Package signals scheduling helpers run MetricsCollector mounts outside the
// request path. Samples land in the same Store injected into L2 scoring so all
// consumers observe identical source, generation, and validity metadata.
package signals

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Collector is the narrow host projection of a MetricsCollector mount. The
// plugin runtime Ref satisfies it without exposing raw plugin instances.
type Collector interface {
	CollectSignals(ctx context.Context, call plugin.CallContext, in plugin.CollectSignalsInput) (plugin.SignalBatch, error)
}

// SchedulerConfig bounds one background collector.
type SchedulerConfig struct {
	MountID   string
	PoolID    string
	Interval  time.Duration
	Limit     int
	Timeout   time.Duration
	KeepLate  bool
	Clock     Clock
	Endpoints func() []plugin.Candidate
}

// Scheduler drives CollectSignals in the background. A failed round is
// counted and retried on the next tick; it never blocks request handling or
// overwrites valid older samples with late data.
type Scheduler struct {
	store     *Store
	collector Collector
	config    SchedulerConfig

	mu        sync.Mutex
	cursor    string
	rounds    uint64
	failures  uint64
	skipped   uint64
	collected uint64
}

func NewScheduler(store *Store, collector Collector, config SchedulerConfig) (*Scheduler, error) {
	if store == nil {
		return nil, fmt.Errorf("signals: nil store")
	}
	if collector == nil {
		return nil, fmt.Errorf("signals: nil collector")
	}
	if config.MountID == "" || config.PoolID == "" {
		return nil, fmt.Errorf("signals: mount and pool IDs are required")
	}
	if config.Interval <= 0 {
		config.Interval = 5 * time.Second
	}
	if config.Limit <= 0 {
		config.Limit = 128
	}
	if config.Timeout <= 0 {
		config.Timeout = config.Interval
	}
	if config.Clock == nil {
		config.Clock = wallClock{}
	}
	if config.Endpoints == nil {
		config.Endpoints = func() []plugin.Candidate { return nil }
	}
	return &Scheduler{store: store, collector: collector, config: config}, nil
}

// Run executes collection ticks until ctx is canceled. Collection errors are
// absorbed so a broken collector cannot stop the host loop.
func (s *Scheduler) Run(ctx context.Context) error {
	ticker := time.NewTicker(s.config.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			_, _ = s.CollectOnce(ctx)
		}
	}
}

// CollectOnce performs one bounded collection round and returns the number of
// samples accepted by the Store. Callers may invoke it directly for tests or
// from a host-owned timer.
func (s *Scheduler) CollectOnce(ctx context.Context) (int, error) {
	s.mu.Lock()
	s.rounds++
	cursor := s.cursor
	s.mu.Unlock()

	roundCtx, cancel := context.WithTimeout(ctx, s.config.Timeout)
	defer cancel()
	call := plugin.CallContext{
		MountID: s.config.MountID,
		Mode:    plugin.CallModeLive,
	}
	if deadline, ok := roundCtx.Deadline(); ok {
		call.Deadline = deadline
	}
	batch, err := s.collector.CollectSignals(plugin.WithCall(roundCtx, call), call, plugin.CollectSignalsInput{
		PoolID:    s.config.PoolID,
		Endpoints: s.config.Endpoints(),
		Cursor:    cursor,
		Limit:     s.config.Limit,
	})
	if err != nil {
		s.mu.Lock()
		s.failures++
		s.mu.Unlock()
		return 0, err
	}
	s.store.Upsert(batch.Signals, s.config.KeepLate)
	s.mu.Lock()
	s.cursor = batch.Cursor
	s.collected += uint64(len(batch.Signals))
	for _, signal := range batch.Signals {
		if signal.ExpiresAt.IsZero() || !signal.ExpiresAt.After(s.config.Clock.Now()) {
			s.skipped++
		}
	}
	s.mu.Unlock()
	return len(batch.Signals), nil
}

// Stats reports diagnostics counters for this scheduler.
func (s *Scheduler) Stats() (rounds, collected, failures, skipped uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rounds, s.collected, s.failures, s.skipped
}

// Cursor returns the last successful collector cursor.
func (s *Scheduler) Cursor() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cursor
}
