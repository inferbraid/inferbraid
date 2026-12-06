package signals

// Canonical scheduling signal names shared with MetricsCollector producers.
// Health, load, approximate prefix, and real KV remain distinct namespaces.
const (
	SignalHealthModelReady    = "inferbraid.health.model_ready"
	SignalHealthActiveProbe   = "inferbraid.health.active_probe"
	SignalHealthPassiveBreak  = "inferbraid.health.passive_breaker" //nolint:gosec // G101 false positive on "Pass" in PassiveBreak
	SignalLoadRunningRequests = "inferbraid.load.running_requests"
	SignalLoadWaitingRequests = "inferbraid.load.waiting_requests"
	SignalLoadGPUCacheUsage   = "inferbraid.load.gpu_cache_usage"
	SignalPrefixApproxHit     = "inferbraid.prefix.approx_hit_ratio"
	SignalKVBlockHit          = "inferbraid.kv.block_hit"
)

// Source families distinguish producers. Approximate prefix never shares a
// source with real KV events.
const (
	SourceVLLMProm           = "vllm.prom.v1"
	SourceSGLangProm         = "sglang.prom.v1"
	SourceGenericProm        = "generic-prom.v1"
	SourceHealthModelReady   = "health.model_ready.v1"
	SourceHealthActiveProbe  = "health.active_probe.v1"
	SourceHealthPassiveBreak = "health.passive_breaker.v1"
	SourceKVEvents           = "kv.events.v1"
)
