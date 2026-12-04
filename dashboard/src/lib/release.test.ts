import { describe, expect, it } from 'vitest'
import type { Release, Status } from '../api/types'
import { describePublishReadiness, isReleaseConverged, memberApplySummary } from './release'

const warming: Release = {
  id: 'rel-1',
  requestId: 'req-1',
  releaseGroup: 'default',
  baseRevision: 'base-1',
  candidateRevision: 'cand-2',
  planDigest: 'd',
  state: 'Warming',
  members: [
    { instanceId: 'dp-1', sessionGeneration: '1', prepared: true, appliedRevision: 'base-1' },
    { instanceId: 'dp-2', sessionGeneration: '1', prepared: false },
  ],
}

describe('publish convergence', () => {
  it('does not treat Warming as converged', () => {
    expect(isReleaseConverged(warming)).toBe(false)
    const status: Status = {
      releaseGroups: [{ releaseGroup: 'default', desiredRevision: 'base-1', converged: false }],
    }
    const readiness = describePublishReadiness(warming, status)
    expect(readiness.ready).toBe(false)
    expect(readiness.reason).toMatch(/not converged/i)
  })

  it('summarizes member apply progress', () => {
    expect(memberApplySummary(warming.members)).toBe('1/2 prepared, 1/2 reporting appliedRevision')
  })
})
