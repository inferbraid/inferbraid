import { useFormCopy } from './formCopy'
import type { Source } from '../api/types'
import { isCrdSource, sourceLabel } from '../lib/sources'

export function SourceBadge({ source }: { source?: Source }) {
  const { copy } = useFormCopy()
  const crd = isCrdSource(source)
  return (
    <span className={`badge ${crd ? 'badge-crd' : 'badge-neutral'}`} title={source?.generation ? copy("Source generation {0}", source.generation) : undefined}>
      {source?.kind ? sourceLabel(source) : copy("unknown")}
    </span>
  )
}
