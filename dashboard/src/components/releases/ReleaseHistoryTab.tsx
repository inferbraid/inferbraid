import { ReleaseLink } from './ReleaseLink'
import { useContext, useLayoutEffect, useState } from 'react'
import { LoaderCircle, RotateCcw, Send } from 'lucide-react'
import type { AdminClient } from '../../api/client'
import { ManagedSelectionError } from '../../lib/snapshot'
import type { Release, ReleaseHistoryItem, ResourceSelection, Status } from '../../api/types'
import { getReleaseGroups } from '../../lib/release'
import { denied, managed, ReleaseIntentContext, releaseError, selectionKey, useReleaseIntent } from './useReleaseIntent'

export interface ReleaseHistoryTabProps {
  client: AdminClient
  status: Status
  /** Current draft declarations used for comparison with a historical selection. */
  currentSelections?: ResourceSelection[] | ((releaseGroup: string) => ResourceSelection[])
  onPublished?: (release: Release) => void
}

export function ReleaseHistoryTab({ client, status, currentSelections, onPublished }: ReleaseHistoryTabProps) {
  const groups = getReleaseGroups(status).filter(group => group.releaseGroup)
  const [selected, setGroup] = useState<string>()
  const group = groups.some(g => g.releaseGroup === selected) ? selected! : groups[0]?.releaseGroup ?? ''
  const liveGroup = groups.find(g => g.releaseGroup === group)
  const baseRevision = liveGroup?.desiredRevision ?? ''
  const [items, setItems] = useState<ReleaseHistoryItem[]>([])
  const [refresh, setRefresh] = useState(0)
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const [expanded, setExpanded] = useState<string | null>(null)
  const local = useReleaseIntent(client)
  const intent = useContext(ReleaseIntentContext) ?? local
  let current: ResourceSelection[] | null = null
  const canRollback = ['release.rollback', 'releases.preview', 'releases.create'].every(action =>
    client.can?.(action, undefined, group) !== false)
  let readOnly = false
  try {
    current = typeof currentSelections === 'function' ? currentSelections(group) : currentSelections ?? null
  } catch (err) {
    readOnly = err instanceof ManagedSelectionError
  }
  const { invalidate } = intent
  const available = !!liveGroup
  const signature = JSON.stringify([current, readOnly])
  useLayoutEffect(() => {
    invalidate()
    let active = true
    void Promise.resolve().then(async () => {
      if (!active) return
      setExpanded(null)
      setItems([])
      setError('')
      if (!available) return
      setLoading(true)
      const list = await client.listReleaseHistory({ releaseGroup: group, limit: 50 })
      if (!active) return
      if (list.releaseGroup !== group || list.items?.some(item => item.releaseGroup !== group)) {
        setError('History unavailable for this group.')
        return
      }
      setItems(list.items ?? [])
    }).catch(err => {
      if (active) setError(releaseError(err))
    }).finally(() => {
      if (active) setLoading(false)
    })
    return () => { active = false }
  }, [client, group, available, baseRevision, refresh, signature, invalidate])

  const blocked = !!intent.busy || !!intent.pending
  const problem = error || intent.error
  const accessDenied = problem === denied
  const published = intent.result
  useLayoutEffect(() => {
    if (published) onPublished?.(published)
  }, [published, onPublished])

  return (
    <div className="stack gap-4" data-testid="release-history">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <label className="stack gap-1 text-sm">
          <span className="font-medium text-slate-700">Release group</span>
          <select className="input" value={group} disabled={intent.busy || intent.pending?.releaseGroup === group} onChange={event => setGroup(event.target.value)}>
            {groups.map(g => g.releaseGroup).map(name => (
              <option key={name} value={name}>{name}</option>
            ))}
          </select>
        </label>
        <button type="button" className="btn" onClick={() => setRefresh(n => n + 1)} disabled={loading || blocked || !liveGroup}>Refresh history</button>
      </div>
      {!accessDenied && liveGroup ? <p className="muted text-xs" data-testid="release-current-plan">
        Desired revision <code>{baseRevision || '(none)'}</code> · {liveGroup?.converged == null ? 'application unknown' : liveGroup?.converged ? 'converged' : 'not converged'}
        {current ? ` · ${current.length} declaration(s) in the current selection` : ''}.
      </p> : null}
      {problem ? <p role="alert" className="error" data-testid={problem.startsWith('422') ? 'rollback-422' : undefined}>{problem}</p> : null}
      {!problem && readOnly ? <p className="warn">{managed}</p> : null}
      {intent.pending && intent.pending.releaseGroup !== group ? <p className="warn">Select the original group to check the pending result.</p> : null}
      {!liveGroup ? <p>Choose an authorized release group.</p> : null}
      {!accessDenied && intent.pending && intent.pending.releaseGroup === group && liveGroup ? (
        <div className="warn">{intent.message} <button className="btn" disabled={intent.busy} onClick={() => intent.lookup()}>Check original request</button></div>
      ) : null}
      {published && !problem ? <p role="status" data-testid={`rollback-published-${expanded}`}><ReleaseLink {...published} /> Release {published.id} · revision {published.candidateRevision}. {intent.message}
        <button className="btn" onClick={() => intent.lookup()}>Refresh release</button></p> : null}
      {accessDenied || error || !liveGroup ? null : loading ? (
        <p className="muted flex items-center gap-2 text-sm"><LoaderCircle size={16} className="animate-spin" aria-hidden="true" /> Loading…</p>
      ) : (
        <div className="overflow-x-auto">
          <p className="muted text-xs">Showing up to 50 authorized releases.</p>
          <table className="w-full min-w-[880px] table-fixed text-left text-sm">
            <thead>
              <tr className="border-b border-slate-200 text-xs font-semibold tracking-wide text-slate-500 uppercase">
                <th className="py-2 pr-3">Release ID</th>
                <th className="py-2 pr-3">Committed</th>
                <th className="w-28 py-2 pr-3">State</th>
                <th className="py-2 pr-3">Revision</th>
                <th className="py-2 pr-3">Digest</th>
                <th className="w-48 py-2">Actions</th>
              </tr>
            </thead>
            <tbody>
              {items.filter(item => item.releaseGroup === group).map((item) => {
                const isExpanded = expanded === item.id
                return (
                  <ReleaseRow
                    key={item.id}
                    item={item}
                    expanded={isExpanded}
                    current={current}
                    baseRevision={baseRevision}
                    converged={liveGroup?.converged}
                    approved={isExpanded && !!intent.lock}
                    blocked={blocked}
                    readOnly={!canRollback || readOnly || typeof liveGroup?.desiredRevision !== 'string'}
                    onToggle={() => { intent.invalidate(); setExpanded(isExpanded ? null : item.id) }}
                    onPreview={() => {
                      setExpanded(item.id)
                      void intent.preview(group, baseRevision, item.selections ?? [], req => client.previewRelease(req))
                    }}
                    onPublish={() => intent.publish(req => client.createRelease(req))}
                  />
                )
              })}
            </tbody>
          </table>
          {items.length === 0 ? <p className="muted mt-3 text-sm">No releases on this page.</p> : null}
        </div>
      )}
    </div>
  )
}

function shortId(value: string) {
  if (!value) return 'Unknown'
  return value.length > 22 ? `${value.slice(0, 12)}…${value.slice(-6)}` : value
}

function ReleaseRow({
  item, expanded, current, baseRevision, converged, approved, blocked, readOnly, onToggle, onPreview, onPublish,
}: {
  item: ReleaseHistoryItem
  expanded: boolean
  current: ResourceSelection[] | null
  baseRevision: string
  converged?: boolean
  approved: boolean
  blocked: boolean
  readOnly: boolean
  onToggle: () => void
  onPreview: () => void
  onPublish: () => void
}) {
  const selections = item.selections ?? []
  return (
    <>
      <tr className="border-b border-slate-100" data-testid={`release-row-${item.id}`}>
        <td className="py-2 pr-3 font-mono text-xs wrap-anywhere" title={item.id}>{shortId(item.id)} <ReleaseLink {...item} /></td>
        <td className="py-2 pr-3 text-xs">{item.committedAt ? new Date(item.committedAt).toLocaleString() : '—'}</td>
        <td className="py-2 pr-3"><span className={`badge whitespace-nowrap ${item.state === 'Converged' ? 'badge-ready' : 'badge-pending'}`}>{item.state}</span></td>
        <td className="py-2 pr-3 font-mono text-xs wrap-anywhere" title={item.candidateRevision}>{shortId(item.candidateRevision)}</td>
        <td className="py-2 pr-3 font-mono text-xs wrap-anywhere" title={item.planDigest}>{shortId(item.planDigest)}</td>
        <td className="py-2">
          <div className="flex flex-wrap gap-2">
            <button type="button" className="btn btn-secondary text-xs" data-testid={`expand-release-${item.id}`} disabled={blocked} onClick={onToggle}>
              {expanded ? 'Hide details' : 'Details'}
            </button>
            <button
              type="button"
              className="btn btn-ghost text-xs"
              data-testid={`rollback-${item.id}`}
              disabled={!selections.length || blocked || readOnly}
              title={selections.length ? undefined : 'No selection projection in this release record'}
              onClick={onPreview}
            >
              <RotateCcw size={13} aria-hidden="true" /> Rollback to this release
            </button>
          </div>
        </td>
      </tr>
      {expanded ? (
        <tr className="border-b border-slate-100 bg-slate-50">
          <td colSpan={6} className="p-3" data-testid={`release-details-${item.id}`}>
            <div className="stack gap-2 text-xs wrap-anywhere">
              <p>Release ID <code>{item.id}</code></p>
              <div data-testid={`release-selections-${item.id}`}>
                <p className="font-semibold">Selections at this release ({item.selections ? selections.length : 'unknown'})</p>
                {selections.length ? (
                  <ul className="mt-1 flex flex-wrap gap-1 font-mono">
                    {selections.map((selection) => (
                      <li key={`${selection.namespace}/${selection.kind}/${selection.name}/${selection.revision}`} className="rounded-md border border-slate-200 bg-white px-1.5 py-0.5">
                        {selection.namespace}/{selection.kind}/{selection.name}@{selection.revision}
                      </li>
                    ))}
                  </ul>
                ) : <p className="muted">No selection projection was returned for this record.</p>}
              </div>
              <div data-testid={`release-compare-${item.id}`}>
                <p className="font-semibold">Compare with current state / plan</p>
                <p className="muted break-all">
                  Desired revision <code>{baseRevision || '(none)'}</code> · {converged == null ? 'application unknown' : converged ? 'converged' : 'not converged'} ·
                  this release <code>{item.candidateRevision}</code> · digest <code>{item.planDigest}</code>
                </p>
                {current && item.selections ? <SelectionComparison history={selections} current={current} /> : <p className="muted">Current selection is not available in this view.</p>}
              </div>
              {approved ? (
                <div className="rounded-lg border border-slate-200 bg-white p-3" data-testid={`rollback-preview-${item.id}`}>
                  <p className="font-semibold">Preview approved for rollback selection</p>
                  <p className="muted">
                    Publish creates a new revision. The historical record stays unchanged.
                  </p>
                  <button type="button" className="btn btn-primary mt-2" data-testid={`publish-rollback-${item.id}`} disabled={blocked} onClick={onPublish}>
                    <Send size={14} aria-hidden="true" /> Publish rollback (new revision)
                  </button>
                </div>
              ) : null}
            </div>
          </td>
        </tr>
      ) : null}
    </>
  )
}

function SelectionComparison({ history, current }: { history: ResourceSelection[]; current: ResourceSelection[] }) {
  const key = (selection: ResourceSelection) => `${selection.namespace}/${selection.kind}/${selection.name}`
  const currentByKey = new Map(current.map((selection) => [selectionKey(selection), selection]))
  const historyByKey = new Map(history.map((selection) => [selectionKey(selection), selection]))
  const onlyHistory = history.filter((selection) => !currentByKey.has(selectionKey(selection)))
  const onlyCurrent = current.filter((selection) => !historyByKey.has(selectionKey(selection)))
  const changed = history.filter((selection) => {
    const other = currentByKey.get(selectionKey(selection))
    return other && other.revision !== selection.revision
  })
  return (
    <div className="stack gap-1">
      <p>Removed since this release: {onlyHistory.length ? onlyHistory.map(key).join(', ') : '—'}</p>
      <p>Added since this release: {onlyCurrent.length ? onlyCurrent.map(key).join(', ') : '—'}</p>
      <p>Revision changed: {changed.length ? changed.map((selection) => `${key(selection)} ${selection.revision} → ${currentByKey.get(selectionKey(selection))?.revision}`).join(', ') : '—'}</p>
    </div>
  )
}
