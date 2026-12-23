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
	return common.CollectEngine(ctx, in, i.cfg, i.fetch, i.clock, common.SourceVLLMProm, engineMappings)
}

var (
	_ plugin.Factory          = Factory{}
	_ plugin.MetricsCollector = (*instance)(nil)
)
