import { describe, expect, it } from 'vitest'
import type { BuiltinPluginInfo } from '../api/types'
import {
  authPlugins, l2StagePlugins, metricsCollectorPlugins, observerPlugins,
  pluginState, publishablePlugins, schemaForPlugin,
} from './pluginSchema'
import { buildPresetPoolSpec, defaultL2Pipeline, providerPresetById } from './providerPresets'

function plugin(overrides: Partial<BuiltinPluginInfo> & { name: string }): BuiltinPluginInfo {
  return {
    version: 'builtin', category: 'l2', runtime: 'builtin',
    key: `${overrides.name}@builtin`, stages: ['Score'], publishable: true,
    ...overrides,
  }
}

const catalog: BuiltinPluginInfo[] = [
  plugin({ name: 'healthy', stages: ['Filter'] }),
  plugin({ name: 'least-request', stages: ['Filter', 'Score'], schemaStatus: 'approved', sensitivePolicy: 'deny', configSchema: { type: 'object', properties: { mode: { type: 'string' } } } }),
  plugin({ name: 'pick', stages: ['Pick'] }),
  plugin({ name: 'session-sticky', stages: ['Score'], publishable: false, state: 'registered', note: 'not wired' }),
  plugin({ name: 'telemetry', category: 'observer', stages: ['ConsumeEvents'], publishable: false, state: 'host-managed', key: 'telemetry@builtin' }),
  plugin({ name: 'api-key', category: 'auth', stages: ['Authenticate'], key: 'api-key@builtin' }),
  plugin({ name: 'access-log', category: 'observer', stages: ['ConsumeEvents'], key: 'access-log@builtin' }),
  plugin({ name: 'vllm', category: 'metrics_collector', stages: ['CollectSignals'], key: 'vllm@builtin' }),
  plugin({ name: 'l2-score-grpc', version: 'v1', category: 'l2', runtime: 'grpc', key: 'l2-score-grpc@v1', stages: ['Score'] }),
]

describe('dynamic plugin catalog', () => {
  it('filters by publishable, category and stage, and never offers telemetry or registered-only plugins', () => {
    expect(l2StagePlugins(catalog, 'score').map((item) => item.key)).toEqual(['least-request@builtin', 'l2-score-grpc@v1'])
    expect(l2StagePlugins(catalog, 'filter').map((item) => item.key)).toEqual(['healthy@builtin', 'least-request@builtin'])
    expect(l2StagePlugins(catalog, 'pick').map((item) => item.key)).toEqual(['pick@builtin'])
    expect(publishablePlugins(catalog, { category: 'observer', stages: ['ConsumeEvents'] }).map((item) => item.key))
      .toEqual(['access-log@builtin'])
    expect(pluginState(catalog[4])).toBe('Host-Managed')
    expect(pluginState(catalog[3])).toBe('Registered')
    expect(pluginState(catalog[0])).toBe('Publishable')
    expect(metricsCollectorPlugins(catalog).map((item) => item.key)).toEqual(['vllm@builtin'])
    expect(authPlugins(catalog).map((item) => item.key)).toEqual(['api-key@builtin'])
    expect(observerPlugins(catalog).map((item) => item.key)).toEqual(['access-log@builtin'])
    expect(schemaForPlugin(catalog, 'least-request@builtin')).toEqual({ type: 'object', properties: { mode: { type: 'string' } } })
  })

  it.each(['schemaStatus', 'sensitivePolicy'] as const)('withholds the editable schema without %s', (marker) => {
    const entry = { ...catalog[1] }
    delete entry[marker]
    expect(schemaForPlugin([entry], 'least-request@builtin')).toBeUndefined()
  })

  it('builds standard BackendPoolSpec drafts from provider presets', () => {
    const external = providerPresetById('openai')!
    const spec = buildPresetPoolSpec(external, {
      namespace: 'default', name: 'openai', address: 'https://api.openai.com', credentialRef: 'openai-key', catalog,
    })
    expect(spec.kind).toBe('external')
    expect(spec.credentialRef).toBe('openai-key')
    expect(spec.upstreamAuth).toBe('credential')
    expect(spec.staticEndpoints).toHaveLength(1)
    expect(spec.l2Pipeline).toEqual({})
    expect(spec.metricsCollectors).toBeUndefined()

    const selfHosted = providerPresetById('vllm')!
    const local = buildPresetPoolSpec(selfHosted, {
      namespace: 'default', name: 'vllm', address: 'http://127.0.0.1:8000',
      upstreamModel: 'Qwen/Qwen3-8B', catalog,
      endpoints: [
        { id: 'ep-1', generation: '1', address: 'http://127.0.0.1:8000', selectable: true },
        { id: 'ep-2', generation: '1', address: 'http://127.0.0.1:8001', selectable: false },
      ],
    })
    expect(local.kind).toBe('self_hosted')
    expect(local.upstreamModel).toBe('Qwen/Qwen3-8B')
    expect(local.staticEndpoints).toHaveLength(2)
    expect(local.metricsCollectors).toEqual([{ active: 'vllm@builtin' }])
    expect(defaultL2Pipeline(catalog).filter).toEqual([{ active: 'healthy@builtin' }])
  })
})
