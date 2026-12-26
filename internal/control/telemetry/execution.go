package telemetry

import (
	"sync"
	"time"

	api "github.com/inferbraid/inferbraid/api/admin/v1"
)

const executionTTL = 10 * time.Minute

// ExecutionStore retains only fixed host projections. A restart loses the ring.
type ExecutionStore struct {
	mu   sync.RWMutex
	ring [4096]api.ExecutionFact
	next uint64
}

func (s *ExecutionStore) Append(f api.ExecutionFact) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ring[s.next%uint64(len(s.ring))] = f
	s.next++
}

func (s *ExecutionStore) Executions(ns, group, id, attempt string) api.ExecutionPage {
	now := time.Now()
	p := api.ExecutionPage{SourceVersion: "host/attribution/v1", Items: []api.ExecutionFact{}, AsOf: now.UnixMilli(), RetentionMs: executionTTL.Milliseconds(), Reason: "no_evidence"}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for i := uint64(1); i <= min(s.next, uint64(len(s.ring))); i++ {
		f := s.ring[(s.next-i)%uint64(len(s.ring))]
		if f.Namespace != ns || f.ReleaseGroup != group || f.RequestID != id || attempt != "" && f.AttemptID != attempt || f.Observed < p.AsOf-p.RetentionMs || f.Observed > p.AsOf {
			continue
		}
		if len(p.Items) == 256 {
			p.Truncated = true
			break
		}
		if p.Watermark == nil || *p.Watermark < f.Observed {
			v := f.Observed
			p.Watermark = &v
		}
		p.Items = append(p.Items, f)
		p.Reason = "loss_unknown"
	}
	return p
}
