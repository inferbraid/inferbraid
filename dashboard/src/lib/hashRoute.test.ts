import { describe, expect, it } from 'vitest'
import type { WorkspaceView } from '../components/SideNav'
import { formatCanonicalHashRoute, formatHashRoute, parseHashRoute } from './hashRoute'

describe('hashRoute logs filters', () => {
  it('round-trips request log query parameters', () => {
    const parsed = parseHashRoute('#/logs?routeKey=mock-gpt&poolId=pool-a&subject=demo')
    expect(parsed.view).toBe('logs')
    expect(parsed.logsFilter).toEqual({
      routeKey: 'mock-gpt',
      poolId: 'pool-a',
      subject: 'demo',
    })
    expect(formatHashRoute(parsed)).toBe('#/logs?routeKey=mock-gpt&poolId=pool-a&subject=demo')
  })

  it('accepts short pool and route aliases', () => {
    const parsed = parseHashRoute('#/logs?route=chat&pool=primary')
    expect(parsed.logsFilter).toEqual({ routeKey: 'chat', poolId: 'primary' })
  })

  it('ignores empty logs query', () => {
    expect(parseHashRoute('#/logs?')).toEqual({ view: 'logs' })
    expect(formatHashRoute({ view: 'logs' })).toBe('#/logs')
  })

  it('accepts the canonical plural view paths and formats them canonically', () => {
    const aliases: [string, WorkspaceView][] = [
      ['#/credentials', 'credential'],
      ['#/pools', 'pool'],
      ['#/entries', 'entry'],
      ['#/routes', 'route'],
      ['#/plugin-versions', 'plugin'],
      ['#/playground', 'explain'],
    ]
    for (const [hash, view] of aliases) {
      expect(parseHashRoute(hash)).toEqual({ view })
      expect(formatCanonicalHashRoute({ view })).toBe(hash)
    }
    expect(parseHashRoute('#/pools/default/primary')).toEqual({
      view: 'pool', namespace: 'default', name: 'primary',
    })
    expect(formatHashRoute({ view: 'explain' })).toBe('#/playground')
  })

  it('round-trips namespace, status, operation and request filters symmetrically', () => {
    const hash = '#/logs?routeKey=demo-model&poolId=gpu-pool&subject=demo-app&namespace=default'
      + '&statusClass=5xx&operationId=openai.chat&requestId=req-42&from=2026-01-01T00%3A00%3A00Z&to=2026-01-02T00%3A00%3A00Z'
    const parsed = parseHashRoute(hash)
    expect(parsed.logsFilter).toEqual({
      routeKey: 'demo-model',
      poolId: 'gpu-pool',
      subject: 'demo-app',
      namespace: 'default',
      statusClass: '5xx',
      operationId: 'openai.chat',
      requestId: 'req-42',
      from: '2026-01-01T00:00:00Z',
      to: '2026-01-02T00:00:00Z',
    })
    expect(formatHashRoute(parsed)).toBe(hash)
    expect(formatCanonicalHashRoute(parsed)).toBe(hash)
  })

  it('keeps a view-level namespace in the hash for Overview/Logs sync', () => {
    expect(parseHashRoute('#/overview?namespace=team-a')).toEqual({ view: 'overview', namespace: 'team-a' })
    expect(formatCanonicalHashRoute({ view: 'overview', namespace: 'team-a' }))
      .toBe('#/overview?namespace=team-a')
  })
})