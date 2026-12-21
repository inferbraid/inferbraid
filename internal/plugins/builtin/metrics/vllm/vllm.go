// Package vllm implements the builtin vLLM Prometheus metrics collector.
package vllm

import (
	"context"
	"time"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/metrics/common"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Factory registers vllm@builtin.
type Factory struct {
	Fetch common.Fetcher
	Clock common.Clock
}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "vllm",
		Version:  "builtin",
		Category: plugin.CategoryMetricsCollector,
		Runtime:  plugin.RuntimeBuiltin,
		Stages:   []string{plugin.StageCollectSignals},
		ConfigSchema: `{
			"type":"object",
			"properties":{
				"ttlSeconds":{"type":"integer","minimum":1},
				"path":{"type":"string"},
				"mappings":{"type":"object"}
			},
			"additionalProperties":false
		}`,
	}
}

var engineMappings = []common.MetricMapping{
	{PromName: "DCGM_FI_DEV_GPU_UTIL", SignalName: common.SignalGPUUtilization, Semantic: common.SemanticLoadV1},
	{PromName: "vllm:num_requests_running", SignalName: common.SignalLoadRunningRequests, Semantic: common.SemanticLoadV1},
	{PromName: "vllm_num_requests_running", SignalName: common.SignalLoadRunningRequests, Semantic: common.SemanticLoadV1},
	{PromName: "vllm:num_requests_waiting", SignalName: common.SignalLoadWaitingRequests, Semantic: common.SemanticLoadV1},
	{PromName: "vllm_num_requests_waiting", SignalName: common.SignalLoadWaitingRequests, Semantic: common.SemanticLoadV1},
	{PromName: "vllm:kv_cache_usage_perc", SignalName: common.SignalLoadGPUCacheUsage, Semantic: common.SemanticLoadV1},
	{PromName: "vllm:gpu_cache_usage_perc", SignalName: common.SignalLoadGPUCacheUsage, Semantic: common.SemanticLoadV1},
	{PromName: "vllm_gpu_cache_usage_perc", SignalName: common.SignalLoadGPUCacheUsage, Semantic: common.SemanticLoadV1},
	// Approximate prefix preference — never emitted as a KV hit.
	{PromName: "vllm:prefix_cache_hit_rate", SignalName: common.SignalPrefixApproxHit, Semantic: common.SemanticPrefixV1},
	{PromName: "vllm_prefix_cache_hit_rate", SignalName: common.SignalPrefixApproxHit, Semantic: common.SemanticPrefixV1},
}

type instance struct {
	cfg   common.CollectorConfig
	fetch common.Fetcher
	clock common.Clock
}

// Create implements plugin.Factory.
func (f Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	cfg := common.CollectorConfig{Path: "/metrics", TTLSeconds: int(common.DefaultTTL / time.Second)}
	if err := common.DecodeConfig(raw, &cfg); err != nil {
		return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid vllm collector config", err)
	}
	clock := f.Clock
	if clock == nil {
		clock = common.WallClock()
	}
	return &instance{cfg: cfg, fetch: f.Fetch, clock: clock}, nil
}

func (i *instance) Close(context.Context) error { return nil }

// CollectSignals scrapes vLLM metrics and emits normalized scheduling signals.
func (i *instance) CollectSignals(ctx context.Context, in plugin.CollectSignalsInput) (plugin.SignalBatch, error) {
	page, next, err := common.PageEndpoints(in.Endpoints, in.Cursor, in.Limit)
	if err != nil {
		return plugin.SignalBatch{}, plugin.WrapError(plugin.KindInvalidOutput, "bad_cursor", "invalid collect cursor", err)
	}
	ttl := time.Duration(i.cfg.TTLSeconds) * time.Second
	now := i.clock.Now().UTC()
	out := make([]plugin.Signal, 0)
	for _, ep := range page {
		body, err := common.ResolveBody(ctx, ep, i.fetch, i.cfg.Path)
		if err == nil && len(body) > 0 {
			if samples, parseErr := common.ParsePromText(body); parseErr == nil {
				out = append(out, common.BuildMappedSignals(samples, common.NormalizeOptions{
					Endpoint:        ep,
					Source:          common.SourceVLLMProm,
					SemanticVersion: common.SemanticLoadV1,
					SampledAt:       now,
					TTL:             ttl,
					Mappings:        i.cfg.Mappings,
				}, engineMappings)...)
			}
		}
		out = append(out, common.HealthSignals(ep, now, ttl)...)
		out = append(out, common.KVSignals(ep, now, ttl)...)
	}
	return plugin.SignalBatch{Signals: out, Cursor: next}, nil
}

var (
	_ plugin.Factory          = Factory{}
	_ plugin.MetricsCollector = (*instance)(nil)
)
