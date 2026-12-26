package common

import (
	"context"
	"sync"
	"time"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// CollectEngine processes one page in stable order with bounded parallel I/O.
func CollectEngine(ctx context.Context, in plugin.CollectSignalsInput, cfg CollectorConfig, fetch Fetcher, clock Clock, source string, mappings []MetricMapping) (plugin.SignalBatch, error) {
	page, next, err := PageEndpoints(in.Endpoints, in.Cursor, in.Limit)
	if err != nil {
		return plugin.SignalBatch{}, plugin.WrapError(plugin.KindInvalidOutput, "bad_cursor", "invalid collect cursor", err)
	}
	ttl := time.Duration(cfg.TTLSeconds) * time.Second
	now := clock.Now().UTC()
	results := make([][]plugin.Signal, len(page))
	budget, stop := context.WithTimeout(ctx, 4*time.Second)
	defer stop()
	jobs := make(chan int)
	var wg sync.WaitGroup
	for range min(8, len(page)) {
		wg.Go(func() {
			for index := range jobs {
				ep := page[index]
				scrape, cancel := context.WithTimeout(budget, time.Second)
				body, err := ResolveBody(scrape, ep, fetch, cfg.Path)
				cancel()
				var out []plugin.Signal
				replace := source == SourceVLLMProm && ep.Attrs[AttrMetricsURL] != ""
				if err == nil && (body != nil || ep.Attrs[AttrMetricsURL] != "") {
					if samples, parseErr := ParsePromText(body); parseErr == nil {
						replace = true
						out = BuildMappedSignals(samples, NormalizeOptions{Endpoint: ep, Source: source, SemanticVersion: SemanticLoadV1, SampledAt: now, TTL: ttl, Mappings: cfg.Mappings}, mappings)
					}
				}
				// A failed vLLM scrape must not leave a previous queue vote active.
				if replace {
					out = withWithdrawals(out, ep, source, now, mappings)
				}
				out = append(out, HealthSignals(ep, now, ttl)...)
				results[index] = append(out, KVSignals(ep, now, ttl)...)
			}
		})
	}
dispatch:
	for index := range page {
		select {
		case <-budget.Done():
			break dispatch
		case jobs <- index:
		}
	}
	close(jobs)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return plugin.SignalBatch{}, err
	}
	batch := plugin.SignalBatch{Cursor: next}
	for index, result := range results {
		if result == nil && source == SourceVLLMProm && page[index].Attrs[AttrMetricsURL] != "" {
			result = withWithdrawals(nil, page[index], source, now, mappings)
		}
		batch.Signals = append(batch.Signals, result...)
	}
	return batch, nil
}

func withWithdrawals(out []plugin.Signal, ep plugin.Candidate, source string, now time.Time, mappings []MetricMapping) []plugin.Signal {
	// Successful scrapes replace the complete mapped view. A zero-duration
	// record withdraws an absent or ambiguous metric without extending TTL.
	seen := make(map[string]bool, len(mappings))
	for _, sig := range out {
		seen[sig.Name] = true
	}
	for _, m := range mappings {
		if !seen[m.SignalName] {
			seen[m.SignalName] = true
			out = append(out, plugin.Signal{EndpointID: ep.ID, Generation: ep.Generation, Name: m.SignalName, Source: source, SemanticVersion: m.Semantic, SampledAt: now, ExpiresAt: now})
		}
	}
	return out
}
