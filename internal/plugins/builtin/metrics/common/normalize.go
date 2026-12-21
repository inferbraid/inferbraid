package common

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Clock supplies sample timestamps for collectors.
type Clock interface {
	Now() time.Time
}

type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now() }

// Fetcher retrieves raw Prometheus exposition bytes for an endpoint.
type Fetcher interface {
	Fetch(ctx context.Context, url string) ([]byte, error)
}

// HTTPFetcher scrapes metrics over HTTP.
type HTTPFetcher struct {
	Client *http.Client
}

// Fetch implements Fetcher.
func (f HTTPFetcher) Fetch(ctx context.Context, url string) ([]byte, error) {
	client := f.Client
	if client == nil {
		client = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	bounded := *client
	bounded.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := bounded.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("metrics: scrape status %d", resp.StatusCode)
	}
	const limit = 4 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if len(raw) > limit {
		return nil, fmt.Errorf("metrics: response exceeds %d bytes", limit)
	}
	return raw, err
}

// CollectorConfig is shared collector tuning.
type CollectorConfig struct {
	TTLSeconds int               `json:"ttlSeconds"`
	Path       string            `json:"path"`
	Mappings   map[string]string `json:"mappings"` // prom metric -> signal name (generic-prom)
}

// DefaultTTL is used when config omits ttlSeconds.
const DefaultTTL = 15 * time.Second

// NormalizeOptions controls how engine samples become plugin signals.
type NormalizeOptions struct {
	Endpoint        plugin.Candidate
	Source          string
	SemanticVersion string
	SampledAt       time.Time
	TTL             time.Duration
	Mappings        map[string]string // optional override/extension
}

// MetricMapping maps a Prometheus metric name onto a normalized signal.
type MetricMapping struct {
	PromName   string
	SignalName string
	Semantic   string
}

// BuildMappedSignals converts samples using the provided engine mappings.
// Approximate prefix metrics are emitted under SignalPrefixApproxHit and never
// as KV hits.
func BuildMappedSignals(samples []Sample, opts NormalizeOptions, engine []MetricMapping) []plugin.Signal {
	ttl := opts.TTL
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	sampled := opts.SampledAt
	if sampled.IsZero() {
		sampled = time.Now().UTC()
	}
	expires := sampled.Add(ttl)
	lookup := make(map[string]MetricMapping, len(engine)+len(opts.Mappings))
	for _, m := range engine {
		lookup[m.PromName] = m
	}
	for promName, signalName := range opts.Mappings {
		sem := SemanticLoadV1
		if signalName == SignalPrefixApproxHit {
			sem = SemanticPrefixV1
		}
		if signalName == SignalKVBlockHit {
			// generic mappings must not silently promote load counters to KV.
			continue
		}
		lookup[promName] = MetricMapping{PromName: promName, SignalName: signalName, Semantic: sem}
	}

	out := make([]plugin.Signal, 0, len(lookup))
	seen := map[string]struct{}{}
	gpuSamples := 0
	for _, sample := range samples {
		if lookup[sample.Name].SignalName == SignalGPUUtilization {
			gpuSamples++
		}
	}
	for _, sample := range samples {
		m, ok := lookup[sample.Name]
		if !ok {
			continue
		}
		if m.SignalName == SignalGPUUtilization && gpuSamples != 1 {
			continue
		}
		if _, dup := seen[m.SignalName]; dup {
			continue
		}
		seen[m.SignalName] = struct{}{}
		sem := m.Semantic
		if sem == "" {
			sem = opts.SemanticVersion
		}
		out = append(out, plugin.Signal{
			EndpointID:      opts.Endpoint.ID,
			Generation:      opts.Endpoint.Generation,
			Name:            m.SignalName,
			Value:           sample.Value,
			Source:          opts.Source,
			SemanticVersion: sem,
			SampledAt:       sampled,
			ExpiresAt:       expires,
		})
	}
	return out
}

// HealthSignals emits distinct health inputs from candidate attributes.
// These are never conflated with discovery membership or load gauges.
func HealthSignals(endpoint plugin.Candidate, sampled time.Time, ttl time.Duration) []plugin.Signal {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	if sampled.IsZero() {
		sampled = time.Now().UTC()
	}
	expires := sampled.Add(ttl)
	type spec struct {
		attr   string
		name   string
		source string
	}
	specs := []spec{
		{AttrHealthModelReady, SignalHealthModelReady, SourceHealthModelReady},
		{AttrHealthActiveProbe, SignalHealthActiveProbe, SourceHealthActiveProbe},
		{AttrHealthPassiveBreak, SignalHealthPassiveBreak, SourceHealthPassiveBreak},
	}
	out := make([]plugin.Signal, 0, len(specs))
	for _, s := range specs {
		raw, ok := endpoint.Attrs[s.attr]
		if !ok || strings.TrimSpace(raw) == "" {
			continue
		}
		value, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			continue
		}
		out = append(out, plugin.Signal{
			EndpointID:      endpoint.ID,
			Generation:      endpoint.Generation,
			Name:            s.name,
			Value:           value,
			Source:          s.source,
			SemanticVersion: SemanticHealthV1,
			SampledAt:       sampled,
			ExpiresAt:       expires,
		})
	}
	return out
}

// KVEvent is a real KV cache event; never inferred from approximate prefix.
type KVEvent struct {
	Hit         float64 `json:"hit"`
	ModelVer    string  `json:"modelVersion"`
	CacheDomain string  `json:"cacheDomain"`
	SampledUnix int64   `json:"sampledUnixMs"`
	ExpiresUnix int64   `json:"expiresUnixMs"`
}

// KVSignals parses AttrKVEventsJSON and emits version-isolated KV signals.
// Isolation key is model version + instance generation + cache domain.
func KVSignals(endpoint plugin.Candidate, fallbackSampled time.Time, ttl time.Duration) []plugin.Signal {
	raw := strings.TrimSpace(endpoint.Attrs[AttrKVEventsJSON])
	if raw == "" {
		return nil
	}
	var events []KVEvent
	if err := json.Unmarshal([]byte(raw), &events); err != nil {
		return nil
	}
	modelVer := endpoint.Attrs[AttrModelVersion]
	cacheDomain := endpoint.Attrs[AttrCacheDomain]
	out := make([]plugin.Signal, 0, len(events))
	for _, ev := range events {
		mv := ev.ModelVer
		if mv == "" {
			mv = modelVer
		}
		cd := ev.CacheDomain
		if cd == "" {
			cd = cacheDomain
		}
		if mv == "" || cd == "" || endpoint.Generation == "" {
			// Incomplete isolation — drop rather than cross-contaminate.
			continue
		}
		sampled := fallbackSampled
		if ev.SampledUnix > 0 {
			sampled = time.UnixMilli(ev.SampledUnix).UTC()
		}
		expires := sampled.Add(ttl)
		if ev.ExpiresUnix > 0 {
			expires = time.UnixMilli(ev.ExpiresUnix).UTC()
		}
		source := fmt.Sprintf("%s/model=%s/domain=%s", SourceKVEvents, mv, cd)
		out = append(out, plugin.Signal{
			EndpointID:      endpoint.ID,
			Generation:      endpoint.Generation,
			Name:            SignalKVBlockHit,
			Value:           ev.Hit,
			Source:          source,
			SemanticVersion: SemanticKVV1,
			SampledAt:       sampled,
			ExpiresAt:       expires,
		})
	}
	return out
}

// ResolveBody returns metrics text from attrs or by fetching metrics_url.
func ResolveBody(ctx context.Context, endpoint plugin.Candidate, fetch Fetcher, defaultPath string) ([]byte, error) {
	if text := endpoint.Attrs[AttrMetricsText]; text != "" {
		return []byte(text), nil
	}
	url := strings.TrimSpace(endpoint.Attrs[AttrMetricsURL])
	if url == "" {
		return nil, nil
	}
	if defaultPath != "" && !strings.Contains(url, "/") {
		url = strings.TrimRight(url, "/") + defaultPath
	}
	if fetch == nil {
		fetch = HTTPFetcher{}
	}
	return fetch.Fetch(ctx, url)
}

// PageEndpoints applies cursor/limit pagination over the authorized endpoint list.
// Cursor is a decimal start index.
func PageEndpoints(endpoints []plugin.Candidate, cursor string, limit int) ([]plugin.Candidate, string, error) {
	start := 0
	if strings.TrimSpace(cursor) != "" {
		n, err := strconv.Atoi(cursor)
		if err != nil || n < 0 {
			return nil, "", fmt.Errorf("metrics: bad cursor %q", cursor)
		}
		start = n
	}
	if start > len(endpoints) {
		start = len(endpoints)
	}
	if limit <= 0 || limit > len(endpoints)-start {
		limit = len(endpoints) - start
	}
	page := endpoints[start : start+limit]
	next := ""
	if start+limit < len(endpoints) {
		next = strconv.Itoa(start + limit)
	}
	return page, next, nil
}

// DecodeConfig parses shared collector JSON config.
func DecodeConfig(raw []byte, cfg *CollectorConfig) error {
	if cfg.TTLSeconds == 0 {
		cfg.TTLSeconds = int(DefaultTTL / time.Second)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(cfg); err != nil {
		return err
	}
	if cfg.TTLSeconds <= 0 {
		return fmt.Errorf("ttlSeconds must be positive")
	}
	return nil
}

// WallClock returns the default clock.
func WallClock() Clock { return wallClock{} }
