// Package sglang implements the builtin SGLang Prometheus metrics collector.
package sglang

import (
	"context"
	"time"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/metrics/common"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Factory registers sglang@builtin.
type Factory struct {
	Fetch common.Fetcher
	Clock common.Clock
}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "sglang",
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
	{PromName: "sglang:num_running_requests", SignalName: common.SignalLoadRunningRequests, Semantic: common.SemanticLoadV1},
	{PromName: "sglang_num_running_requests", SignalName: common.SignalLoadRunningRequests, Semantic: common.SemanticLoadV1},
	{PromName: "sglang:num_queue_requests", SignalName: common.SignalLoadWaitingRequests, Semantic: common.SemanticLoadV1},
	{PromName: "sglang_num_queue_requests", SignalName: common.SignalLoadWaitingRequests, Semantic: common.SemanticLoadV1},
	{PromName: "sglang:token_usage", SignalName: common.SignalLoadGPUCacheUsage, Semantic: common.SemanticLoadV1},
	{PromName: "sglang_token_usage", SignalName: common.SignalLoadGPUCacheUsage, Semantic: common.SemanticLoadV1},
	{PromName: "sglang:prefix_cache_hit_rate", SignalName: common.SignalPrefixApproxHit, Semantic: common.SemanticPrefixV1},
	{PromName: "sglang_prefix_hit_rate", SignalName: common.SignalPrefixApproxHit, Semantic: common.SemanticPrefixV1},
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
		return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid sglang collector config", err)
	}
	clock := f.Clock
	if clock == nil {
		clock = common.WallClock()
	}
	return &instance{cfg: cfg, fetch: f.Fetch, clock: clock}, nil
}

func (i *instance) Close(context.Context) error { return nil }

// CollectSignals scrapes SGLang metrics and emits normalized scheduling signals.
func (i *instance) CollectSignals(ctx context.Context, in plugin.CollectSignalsInput) (plugin.SignalBatch, error) {
	return common.CollectEngine(ctx, in, i.cfg, i.fetch, i.clock, common.SourceSGLangProm, engineMappings)
}

var (
	_ plugin.Factory          = Factory{}
	_ plugin.MetricsCollector = (*instance)(nil)
)
