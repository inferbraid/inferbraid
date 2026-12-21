// Package common provides shared Prometheus scrape helpers and normalized
// scheduling signal names for builtin metrics collectors.
package common

// Standard scheduling signal names. Health, load, approximate prefix, and
// real KV events stay in distinct namespaces.
const (
	SignalHealthModelReady    = "inferbraid.health.model_ready"
	SignalHealthActiveProbe   = "inferbraid.health.active_probe"
	SignalHealthPassiveBreak  = "inferbraid.health.passive_breaker" //nolint:gosec // G101 false positive on "Pass" in PassiveBreak
	SignalLoadRunningRequests = "inferbraid.load.running_requests"
	SignalLoadWaitingRequests = "inferbraid.load.waiting_requests"
	SignalGPUUtilization      = "inferbraid.load.gpu_utilization_percent"
	SignalLoadGPUCacheUsage   = "inferbraid.load.gpu_cache_usage"
	SignalPrefixApproxHit     = "inferbraid.prefix.approx_hit_ratio"
	SignalKVBlockHit          = "inferbraid.kv.block_hit"
)

// Source identifiers keep producers and semantic families distinct.
const (
	SourceVLLMProm           = "vllm.prom.v1"
	SourceSGLangProm         = "sglang.prom.v1"
	SourceGenericProm        = "generic-prom.v1"
	SourceHealthModelReady   = "health.model_ready.v1"
	SourceHealthActiveProbe  = "health.active_probe.v1"
	SourceHealthPassiveBreak = "health.passive_breaker.v1"
	SourceKVEvents           = "kv.events.v1"
)

// Semantic versions for normalized families.
const (
	SemanticLoadV1   = "load.v1"
	SemanticHealthV1 = "health.v1"
	SemanticPrefixV1 = "prefix.approx.v1"
	SemanticKVV1     = "kv.events.v1"
)

// Candidate attribute keys populated by the host or test fixtures.
const (
	AttrMetricsURL         = "metrics_url"
	AttrMetricsText        = "metrics_text"
	AttrHealthModelReady   = "health_model_ready"
	AttrHealthActiveProbe  = "health_active_probe"
	AttrHealthPassiveBreak = "health_passive_breaker"
	AttrModelVersion       = "model_version"
	AttrCacheDomain        = "cache_domain"
	AttrKVEventsJSON       = "kv_events_json"
)
