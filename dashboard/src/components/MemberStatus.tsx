import type { Release } from '../api/types'
import { memberApplySummary } from '../lib/release'

export function MemberStatus({ release }: { release?: Release | null }) {
  if (!release) {
    return <p className="muted">Select a release to view member apply status.</p>
  }
  return (
    <section className="stack" aria-label="Member apply status">
      <div>
        <h3>Member apply status</h3>
        <p className="muted mt-1 text-xs">Release <code>{release.id}</code> · {release.state}</p>
        <p className="mt-1 text-sm" data-testid="member-summary">{release.memberSummary ?? memberApplySummary(release.members)}</p>
      </div>
      {release.issues?.length ? <p className="warn">Review the authorized release record for reported issues.</p> : null}
    </section>
  )
}
