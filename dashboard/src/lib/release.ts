import type { Release, ReleaseGroupStatus, ReleaseMemberStatus, Status } from '../api/types'

export function isReleaseConverged(release: Release | undefined): boolean {
  return (release?.state ?? '').toLowerCase() === 'converged'
}

export function getReleaseGroups(status?: Status | null): ReleaseGroupStatus[] {
  if (Array.isArray(status?.releaseGroups)) return status.releaseGroups
  if (!status?.releaseGroup || typeof status.committedRevision !== 'string') return []
  return [{
    releaseGroup: status.releaseGroup,
    desiredRevision: status.committedRevision,
    converged: status.converged,
  }]
}

export function releaseGroupConverged(status: Status | undefined, releaseGroup: string): boolean {
  const group = getReleaseGroups(status).find((g) => g.releaseGroup === releaseGroup)
  return group?.converged === true
}

export function describePublishReadiness(release: Release | undefined, status: Status | undefined): {
  ready: boolean
  reason: string
} {
  if (!release) {
    return { ready: false, reason: 'No release selected.' }
  }
  if (isReleaseConverged(release)) {
    return { ready: true, reason: `Release ${release.id} is Converged.` }
  }
  const group = getReleaseGroups(status).find((item) => item.releaseGroup === release.releaseGroup)
  if (group?.converged == null) return { ready: false, reason: 'Application status unknown. Check the original release.' }
  const groupOk = group.converged
  if (!groupOk) {
    return {
      ready: false,
      reason: `Release group "${release.releaseGroup}" is not converged (state=${release.state}). Do not treat publish as complete.`,
    }
  }
  return {
    ready: false,
    reason: `Release ${release.id} state is ${release.state}; waiting for member apply.`,
  }
}

export function memberApplySummary(members: ReleaseMemberStatus[] | undefined): string {
  if (!members?.length) return 'No member status reported.'
  const prepared = members.every((m) => typeof m?.prepared === 'boolean')
    ? `${members.filter((m) => m.prepared).length}/${members.length} prepared` : 'Preparation unknown'
  const applied = members.filter((m) => Boolean(m?.appliedRevision)).length
  return applied ? `${prepared}, ${applied}/${members.length} reporting appliedRevision` : `${prepared}, application unknown`
}
