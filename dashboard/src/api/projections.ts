import type { ExplainResponse, Release, Status } from './types'
import { memberApplySummary } from '../lib/release'
import { blockingIssues } from '../lib/validation'

// Older Admin versions include member sessions and diagnostic payloads. Keep only
// display fields so raw objects cannot leak through a later detail or copy view.
export function gatewayStatus(value: Status): Status {
  const { releaseGroup, committedRevision, converged, releaseGroups } = value
  return { releaseGroup, committedRevision, converged, applied: value.applied, appliedRevision: value.appliedRevision,
    releaseGroups: releaseGroups?.map(({ releaseGroup, desiredRevision, converged }) =>
      ({ releaseGroup, desiredRevision, converged })) }
}

export function gatewayRelease(value: Release): Release {
  const { id, requestId, releaseGroup, baseRevision, candidateRevision, planDigest, state, committedAt } = value
  const issues = blockingIssues(value.issues).length
    ? [{ code: 'release_blocked', message: 'Review the authorized release record with your administrator.' }]
    : undefined
  return { id, requestId, releaseGroup, baseRevision, candidateRevision, planDigest, state, committedAt,
    issues, memberSummary: memberApplySummary(value.members) }
}

function record(value: unknown): Record<string, unknown> {
  return value && typeof value === 'object' ? value as Record<string, unknown> : {}
}

function identifier(value: unknown) {
  return typeof value === 'string' && /^[a-zA-Z0-9_@.-]{1,128}$/.test(value) ? value : undefined
}

export function gatewayExplain(value: ExplainResponse): ExplainResponse {
  const trace = record(value.trace)
  const events = Array.isArray(trace.events) ? trace.events.map((item) => {
    const { stage, status, mountId, detail } = record(item)
    const { before, after, scores, selectedId, candidateId } = record(detail)
    return {
      stage: identifier(stage), status: identifier(status), mountId: identifier(mountId),
      detail: {
        before: Array.isArray(before) ? before.map(identifier).filter(Boolean) : undefined,
        after: Array.isArray(after) ? after.map(identifier).filter(Boolean) : undefined,
        selectedId: identifier(selectedId), candidateId: identifier(candidateId),
        scores: Array.isArray(scores) ? scores.map((score) => ({
          candidateId: identifier(record(score).candidateId),
          score: typeof record(score).score === 'number' ? record(score).score : undefined,
        })) : undefined,
      },
    }
  }) : []
  return { revision: value.revision, stub: value.stub, trace: {
    events, selected: { poolId: identifier(record(trace.selected).poolId) },
  } }
}
