import { useFormCopy } from './formCopy'
import type { Release } from '../api/types'
import { memberApplySummary } from '../lib/release'

export function MemberStatus({ release }: { release?: Release | null }) {
  const { copy, zh } = useFormCopy()
  if (!release) {
    return <p className="muted">{copy('Select a release to view member apply status.')}</p>
  }
  const members = release.members ?? []
  const prepared = members.every(member => typeof member?.prepared === 'boolean')
    ? copy('{0}/{1} prepared', members.filter(member => member.prepared).length, members.length)
    : copy('Preparation unknown')
  const applied = members.filter(member => member?.appliedRevision).length
  const summary = !zh ? memberApplySummary(members)
    : !members.length ? copy('No member status reported.')
    : applied ? copy('{0}, {1}/{2} reporting appliedRevision', prepared, applied, members.length)
    : copy('{0}, application unknown', prepared)
  return (
    <section className="stack" aria-label={copy('Member apply status')}>
      <div>
        <h3>{copy('Member apply status')}</h3>
        <p className="muted mt-1 text-xs">{copy('Release')} <code>{release.id}</code> · {release.state}</p>
        <p className="mt-1 text-sm" data-testid="member-summary">{release.memberSummary ?? summary}</p>
      </div>
      {release.issues?.length ? <p className="warn">{copy('Review the authorized release record for reported issues.')}</p> : null}
    </section>
  )
}
