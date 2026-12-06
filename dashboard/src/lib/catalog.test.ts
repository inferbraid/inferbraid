import { describe, expect, it } from 'vitest'
import {
  buildL1Pipeline,
  buildObserverMounts,
  builtinObserverPlugins,
  l1PresetForPipeline,
  l2PresetForPipeline,
  l2Presets,
  pipelineHasMount,
  toggleL2Mount,
} from './catalog'

describe('publishable plugin catalog', () => {
  it('offers the executable builtin observers', () => {
    expect(builtinObserverPlugins).toEqual([
      'access-log@builtin',
      'logobs@builtin',
      'prometheus@builtin',
    ])
  })

  it('builds weighted-only and failover L1 pipelines', () => {
    const targets = [
      { pool: 'a', weight: 100 },
      { pool: 'b', weight: 0 },
    ]
    const weighted = buildL1Pipeline('weights', targets)
    expect(weighted).toEqual({})
    expect(l1PresetForPipeline(weighted, targets)).toBe('weights')
    const withFailover = buildL1Pipeline('weights-failover', targets, { maxAttempts: 2 })
    expect(l1PresetForPipeline(withFailover, targets)).toBe('weights-failover')
    expect(withFailover.failover?.[0]).toMatchObject({
      active: 'failover@builtin',
      config: { order: ['a', 'b'], maxAttempts: 2 },
    })
  })

  it('toggles publishable L2 stage mounts and still matches presets', () => {
    const baseline = JSON.parse(JSON.stringify(l2Presets[0].pipeline))
    expect(l2PresetForPipeline(baseline)).toBe('baseline')
    const withoutHealthy = toggleL2Mount(baseline, 'filter', 'healthy@builtin', false)
    expect(pipelineHasMount(withoutHealthy, 'filter', 'healthy@builtin')).toBe(false)
    expect(l2PresetForPipeline(withoutHealthy)).toBe('custom')
    const restored = toggleL2Mount(withoutHealthy, 'filter', 'healthy@builtin', true)
    expect(l2PresetForPipeline(restored)).toBe('baseline')
  })

  it('builds observer mounts without dropping prior config', () => {
    const mounts = buildObserverMounts(
      ['access-log@builtin', 'prometheus@builtin'],
      [{ active: 'access-log@builtin', config: { queueSize: 32 } }],
    )
    expect(mounts).toEqual([
      { active: 'access-log@builtin', config: { queueSize: 32 } },
      { active: 'prometheus@builtin' },
    ])
  })
})
