import { describe, expect, it } from 'vitest'
import { AdminClient } from './client'
import { createAdminFixtureFetch, createDefaultFixtureState } from './fixture'
import type { RevocationRequest } from './types'

/**
 * Contract compatibility checks for the optional v1 revocation audit fields.
 * The fixture mirrors the Admin API: createdBy comes from the authorized
 * session, never from the request body, and POST responds with 202.
 */
describe('revocation v1 contract', () => {
  it('forwards the optional reason, drops forged createdBy and reads back the audit fields', async () => {
    const state = createDefaultFixtureState()
    const fixtureFetch = createAdminFixtureFetch(state)
    const bodies: Record<string, unknown>[] = []
    const fetchImpl: typeof fetch = (input, init) => {
      if (init?.body) bodies.push(JSON.parse(String(init.body)) as Record<string, unknown>)
      return fixtureFetch(input, init)
    }
    const client = new AdminClient({ getToken: () => 'test-token', fetchImpl })

    const forged = {
      requestId: 'revocation-contract-1',
      releaseGroup: 'default',
      kind: 'credential',
      versionId: 'default/upstream-key@v1',
      cancelInFlight: true,
      reason: 'key rotated',
      createdBy: 'forged-actor',
    } as RevocationRequest & { createdBy: string }
    const accepted = await client.createRevocation(forged)

    expect(accepted.watermark).toBe('1')
    expect(bodies).toHaveLength(1)
    expect(bodies[0]).toMatchObject({
      requestId: 'revocation-contract-1',
      reason: 'key rotated',
      cancelInFlight: true,
    })
    expect(bodies[0]).not.toHaveProperty('createdBy')

    const list = await client.listRevocations('default')
    expect(list.watermark).toBe(1)
    expect(list.records).toHaveLength(1)
    expect(list.records[0].createdBy).toBe('demo-operator')
    expect(list.records[0].reason).toBe('key rotated')
    expect(list.records[0].createdAt).toBe(list.records[0].revokedAt)
    expect(JSON.stringify(list)).not.toContain('forged-actor')
    expect(JSON.stringify(list)).not.toContain('sk-plaintext')
  })

  it('keeps older responses without audit fields typed as optional', async () => {
    const state = createDefaultFixtureState()
    state.revocations = [{
      versionId: 'default/upstream-key@v1', kind: 'credential',
      watermark: 3, revokedAt: '2026-12-12T10:00:00Z',
    }]
    state.revocationWatermark = 3
    const client = new AdminClient({
      getToken: () => 'test-token',
      fetchImpl: createAdminFixtureFetch(state),
    })
    const list = await client.listRevocations()
    expect(list.records[0].createdAt).toBeUndefined()
    expect(list.records[0].createdBy).toBeUndefined()
    expect(list.records[0].reason).toBeUndefined()
    expect(list.records[0].revokedAt).toBe('2026-12-12T10:00:00Z')
  })
})
