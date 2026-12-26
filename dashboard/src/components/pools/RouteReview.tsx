import { useState } from 'react'
import { AdminAPIError, type AdminClient } from '../../api/client'
import type { ListedResource, ModelRouteSpec, RouteTarget } from '../../api/types'
import { isCrdSource } from '../../lib/sources'
import { routeEntryId } from '../common/references'
import { useFormCopy } from '../formCopy'

export interface ModelSyncDraft {
  namespace: string
  entryId: string
  routeKey: string
  spec: ModelRouteSpec
  /** Only the revision reviewed by the operator authorizes replacement. */
  ifMatch?: string
}

interface Review {
  input: string
  writes: ModelSyncDraft[]
  changes: { draft: ModelSyncDraft; previous: RouteTarget[] }[]
}

/** Review the entire batch before any write, including dependent wizard drafts. */
export function useRouteReview(client: AdminClient | undefined, routes: ListedResource[]) {
  const { copy } = useFormCopy()
  const [review, setReview] = useState<Review>()
  function reset() { setReview(undefined) }

  async function prepare(drafts: ModelSyncDraft[]): Promise<ModelSyncDraft[] | undefined> {
    // Only generated route specs enter this key. Never include credential material.
    const input = JSON.stringify(drafts)
    reset()
    if (review?.input === input) return review.writes
    const writes: ModelSyncDraft[] = []
    const changes: Review['changes'] = []
    for (const draft of drafts) {
      const { namespace, entryId, routeKey } = draft
      // Admin stores route names per namespace, even across different entries.
      const listed = routes.find(item => item.kind === 'route' &&
        item.meta.namespace === namespace && item.meta.name === routeKey)
      const conflict = copy('Cannot safely replace {0}/{1}/{2}. Check the route and refresh.', namespace, entryId, routeKey)
      if (listed && (routeEntryId(listed) !== entryId || !client)) throw new Error(conflict)
      if (!client) {
        writes.push(draft)
        continue
      }
      try {
        const { meta, spec, entryId: owner } = await client.getRoute(namespace, entryId, routeKey)
        if (meta.namespace !== namespace || meta.name !== routeKey || owner !== entryId ||
            !meta.revision || isCrdSource(meta.source) || spec.model !== draft.spec.model ||
            (spec.routeKey && spec.routeKey !== routeKey) || spec.operationId !== draft.spec.operationId) {
          throw new Error(conflict)
        }
        changes.push({ draft, previous: spec.targets })
        writes.push({ ...draft, ifMatch: meta.revision, spec: { ...spec, targets: draft.spec.targets } })
      } catch (err) {
        if (!(err instanceof AdminAPIError) || err.status !== 404) throw err
        if (listed) throw new Error(conflict)
        // A missing route stays create-only even if it appears before the PUT.
        writes.push(draft)
      }
    }
    if (!changes.length) return writes
    setReview({ input, writes, changes })
  }

  const notice = review && (
    <div role="alert" tabIndex={-1} ref={element => element?.focus()}
      className="warn stack gap-2 wrap-anywhere" data-testid="route-replacement-review">
      <p>{copy('These routes already exist. Confirm replacement of all targets and weights. No drafts have been written yet.')}</p>
      <ul>
        {review.changes.map(({ draft, previous }) => (
          <li key={draft.routeKey}>
            <code>{draft.namespace}/{draft.entryId}/{draft.routeKey}</code>
            {' · '}{targets(previous)} → {targets(draft.spec.targets)}
          </li>
        ))}
      </ul>
    </div>
  )
  return { prepare, reset, notice, confirmLabel: review && copy('Replace targets and write drafts') }
}

function targets(items: RouteTarget[]) {
  return items.map(({ pool, weight }) => `${pool} (${weight})`).join(', ') || '—'
}
