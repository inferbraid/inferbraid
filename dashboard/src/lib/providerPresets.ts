import type { BackendPoolSpec, BuiltinPluginInfo, Endpoint, PluginMount, StagePipeline } from '../api/types'
import { l2Presets } from './catalog'
import { newEndpointID, type NewResource } from './createResource'
import { l2StagePlugins, metricsCollectorPlugins, mountActive } from './pluginSchema'

/**
 * Front-end only provider templates. Clicking one opens a prefilled new-pool
 * EditorDialog; saving always produces a plain BackendPoolSpec draft.
 */
export interface ProviderPreset {
  id: string
  label: string
  group: 'external' | 'self_hosted'
  description: string
  /** Default upstream base URL / replica address. Empty means "user fills in". */
  address: string
  defaultName: string
  /** Suggested /v1/models probe path for external providers. */
  probePath?: string
  upstreamModel?: string
  authHint: string
}

export const providerPresets: ProviderPreset[] = [
  {
    id: 'openai', label: 'OpenAI', group: 'external',
    description: 'OpenAI API, one HTTPS base URL and an upstream credential reference.',
    address: 'https://api.openai.com', defaultName: 'openai', probePath: '/v1/models',
    authHint: 'Credential material is the full Authorization value, for example "Bearer sk-…".',
  },
  {
    id: 'anthropic', label: 'Anthropic', group: 'external',
    description: 'Anthropic Messages through the OpenAI-compatible gateway path.',
    address: 'https://api.anthropic.com', defaultName: 'anthropic', probePath: '/v1/models',
    authHint: 'Use a Credential carrying the upstream x-api-key / Authorization value.',
  },
  {
    id: 'deepseek', label: 'DeepSeek', group: 'external',
    description: 'DeepSeek OpenAI-compatible API.',
    address: 'https://api.deepseek.com', defaultName: 'deepseek', probePath: '/v1/models',
    authHint: 'Credential material is the full Authorization value.',
  },
  {
    id: 'qwen', label: 'Qwen (DashScope)', group: 'external',
    description: 'Alibaba DashScope OpenAI-compatible mode.',
    address: 'https://dashscope.aliyuncs.com/compatible-mode/v1', defaultName: 'qwen',
    probePath: '/compatible-mode/v1/models',
    authHint: 'Credential material is the full Authorization value for DashScope.',
  },
  {
    id: 'gemini', label: 'Google Gemini (OpenAI compat)', group: 'external',
    description: 'Gemini through the OpenAI compatibility endpoint.',
    address: 'https://generativelanguage.googleapis.com/v1beta/openai', defaultName: 'gemini',
    probePath: '/v1beta/openai/models',
    authHint: 'Credential material is the full Authorization value for Google AI Studio.',
  },
  {
    id: 'custom-openai', label: 'Custom OpenAI-Compatible', group: 'external',
    description: 'Any HTTPS base URL exposing OpenAI-compatible inference and /v1/models.',
    address: '', defaultName: 'custom-openai', probePath: '/v1/models',
    authHint: 'Optional credential reference in the same namespace.',
  },
  {
    id: 'vllm', label: 'vLLM', group: 'self_hosted',
    description: 'vLLM replicas with an upstream model name, metrics collectors and publishable L2 stages.',
    address: 'http://127.0.0.1:8000', defaultName: 'vllm',
    upstreamModel: 'Qwen/Qwen3-8B',
    authHint: 'Local replicas usually need no upstream credential.',
  },
  {
    id: 'sglang', label: 'SGLang', group: 'self_hosted',
    description: 'SGLang replicas with an upstream model name and in-pool endpoint scheduling.',
    address: 'http://127.0.0.1:30000', defaultName: 'sglang',
    upstreamModel: 'Qwen/Qwen3-8B',
    authHint: 'Local replicas usually need no upstream credential.',
  },
  {
    id: 'custom-self-hosted', label: 'Custom Self-Hosted', group: 'self_hosted',
    description: 'Any HTTP/HTTPS replicas that accept OpenAI-compatible upstream requests.',
    address: '', defaultName: 'self-hosted',
    upstreamModel: 'my-model',
    authHint: 'Local replicas usually need no upstream credential.',
  },
]

export function providerPresetById(id: string): ProviderPreset | undefined {
  return providerPresets.find((item) => item.id === id)
}

export interface PresetPoolInput {
  namespace: string
  name: string
  address: string
  upstreamModel?: string
  credentialRef?: string
  /** Multiple replicas (self_hosted only); overrides `address` when provided. */
  endpoints?: Endpoint[]
  catalog?: BuiltinPluginInfo[]
  metricsCollectors?: PluginMount[]
  l2Pipeline?: StagePipeline
}

/** Build the standard BackendPoolSpec; no vendor-specific fields leak into the declaration. */
export function buildPresetPoolSpec(preset: ProviderPreset, input: PresetPoolInput): BackendPoolSpec {
  const external = preset.group === 'external'
  const endpoints: Endpoint[] = external
    ? [{ id: newEndpointID(), generation: '1', address: input.address.trim(), selectable: true }]
    : (input.endpoints?.length ? input.endpoints : [{
      id: newEndpointID(), generation: '1', address: input.address.trim(), selectable: true,
    }])
  const spec: BackendPoolSpec = {
    kind: preset.group,
    protocol: { active: 'openai-chat@builtin' },
    upstreamAuth: input.credentialRef ? 'credential' : 'none',
    ...(input.credentialRef ? { credentialRef: input.credentialRef } : {}),
    ...(input.upstreamModel ? { upstreamModel: input.upstreamModel } : {}),
    capabilities: { operation: 'openai.chat', streaming: 'true' },
    staticEndpoints: endpoints,
    l2Pipeline: external ? {} : (input.l2Pipeline ?? defaultL2Pipeline(input.catalog)),
  }
  const collectors = input.metricsCollectors ?? defaultMetricsCollectors(input.catalog)
  if (!external && collectors.length) spec.metricsCollectors = collectors
  return spec
}

/** Convert a preset into the same NewResource shape used by onCreate. */
export function buildPresetResource(preset: ProviderPreset, input: PresetPoolInput): NewResource {
  return {
    kind: 'pool',
    namespace: input.namespace,
    name: input.name,
    spec: buildPresetPoolSpec(preset, input),
  }
}

/** Only publishable L2 plugins from the live catalog, one per stage. */
export function defaultL2Pipeline(catalog?: BuiltinPluginInfo[]): StagePipeline {
  const pipeline: StagePipeline = {}
  for (const stage of ['filter', 'score', 'pick'] as const) {
    const plugin = l2StagePlugins(catalog, stage)[0]
    if (plugin) pipeline[stage] = [{ active: mountActive(plugin) }]
  }
  return Object.keys(pipeline).length ? pipeline : JSON.parse(JSON.stringify(l2Presets[0].pipeline)) as StagePipeline
}

/** Only publishable metrics_collector / CollectSignals plugins. */
export function defaultMetricsCollectors(catalog?: BuiltinPluginInfo[]): PluginMount[] {
  return metricsCollectorPlugins(catalog).slice(0, 1).map((plugin) => ({ active: mountActive(plugin) }))
}
