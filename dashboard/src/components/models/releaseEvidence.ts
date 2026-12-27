import type { ResourceSelection } from '../../api/types'
import type { ModelRow } from './ModelsHubPanel'

// Index a release once. Missing or ambiguous revisions cannot prove a draft.
export function selectionLookup(selections: ResourceSelection[] = []) {
  const revisions = new Map<string, string | undefined>()
  for (const item of selections) {
    const kind = item.kind === 'Entry' ? 'entry' : item.kind === 'ModelRoute' ? 'route' : item.kind
    if (kind !== 'entry' && kind !== 'route') continue
    const key = JSON.stringify([item.namespace, kind, item.name])
    revisions.set(key, revisions.has(key) ? undefined : item.revision)
  }
  return (row: ModelRow): boolean | undefined => {
    const entry = revisions.get(JSON.stringify([row.namespace, 'entry', row.entryId]))
    const route = revisions.get(JSON.stringify([row.namespace, 'route', row.routeName]))
    if (!entry || !route || !row.entryRevision || !row.revision) return
    return entry === row.entryRevision && route === row.revision
  }
}
