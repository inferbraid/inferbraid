import type { Source } from '../api/types'
import { isCrdSource, sourceLabel } from '../lib/sources'

export function SourceBadge({ source }: { source?: Source }) {
  const crd = isCrdSource(source)
  return (
    <span className={`badge ${crd ? 'badge-crd' : 'badge-neutral'}`} title={source?.generation ? `Source generation ${source.generation}` : undefined}>
      {sourceLabel(source)}
    </span>
  )
}
