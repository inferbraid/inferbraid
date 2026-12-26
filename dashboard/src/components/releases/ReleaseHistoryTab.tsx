import { queryFailure } from '../../lib/availability'
import { useCallback, useEffect, useRef, useState } from 'react'
import { LoaderCircle, RotateCcw, Send } from 'lucide-react'
import type { AdminClient } from '../../api/client'
import { AdminAPIError } from '../../api/client'
import type { PreviewResponse, Release, ReleaseHistoryItem, ResourceSelection, Status } from '../../api/types'
import { getReleaseGroups } from '../../lib/release'
import { blockingIssues, formatIssues } from '../../lib/validation'

export interface ReleaseHistoryTabProps {
  client: AdminClient
  status: Status
  /** Current draft declarations used for comparison with a historical selection. */
  currentSelections?: ResourceSelection[] | ((releaseGroup: string) => ResourceSelection[])
  onPublished?: (release: Release) => void
}

export function ReleaseHistoryTab({ client, status, currentSelections, onPublished }: ReleaseHistoryTabProps) {
  const groups = getReleaseGroups(status)
  const [group, setGroup] = useState(groups[0]?.releaseGroup ?? 'default')
  const [items, setItems] = useState<ReleaseHistoryItem[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [expanded, setExpanded] = useState<string | null>(null)
  const [rollback, setRollback] = useState<{ id: string; preview?: PreviewResponse; busy: boolean; error?: string; published?: string } | null>(null)

  const sequence = useRef(0)
  const canRollback = ['release.rollback', 'releases.preview', 'releases.create'].every((action) =>
    client.can?.(action, undefined, group) !== false)
  const refresh = useCallback(async () => {
    const id = ++sequence.current
    setItems([])
    setRollback((previous) => previous?.published ? previous : null)
    setLoading(true)
    setError(null)
    try {
      const list = await client.listReleaseHistory({ releaseGroup: group, limit: 50 })
      if (id === sequence.current) setItems(list.items ?? [])
    } catch (err) {
      if (id === sequence.current) setError(queryFailure(err))
    } finally {
      if (id === sequence.current) setLoading(false)
    }
  }, [client, group])

  useEffect(() => {
    void refresh()
  }, [refresh])

  const liveGroup = groups.find((item) => item.releaseGroup === group)
  const baseRevision = liveGroup?.desiredRevision ?? ''
  const current = typeof currentSelections === 'function'
    ? safeSelections(() => currentSelections(group))
    : currentSelections ?? null

  async function previewRollback(item: ReleaseHistoryItem) {
    if (!canRollback || !item.selections?.length) return
    const id = sequence.current
    setRollback({ id: item.id, busy: true })
    try {
      const preview = await client.previewRelease({
        releaseGroup: item.releaseGroup,
        baseRevision,
        selections: item.selections,
      })
      if (id !== sequence.current) return
      const issues = blockingIssues(preview.issues)
      setRollback(issues.length
        ? { id: item.id, busy: false, error: `Preview found blocking issues: ${formatIssues(issues).join(' ')}` }
        : { id: item.id, busy: false, preview })
    } catch (err) {
      if (id !== sequence.current) return
      if (err instanceof AdminAPIError && (err.status === 422 || err.code === 'dependency_unsatisfied')) {
        const issues = formatIssues(err.api.issues ?? [])
        setRollback({
          id: item.id,
          busy: false,
          error: `422 dependency_unsatisfied: rollback cannot use this selection. ${
            issues.length ? issues.join(' ') : 'A declaration revision was removed, or a credential / plugin version was revoked.'
          } No bypass rollback was attempted.`,
        })
      } else {
        setRollback({ id: item.id, busy: false, error: err instanceof Error ? err.message : 'Rollback preview failed.' })
      }
    }
  }

  async function publishRollback(item: ReleaseHistoryItem) {
    if (rollback?.id !== item.id || !rollback.preview || !item.selections?.length) return
    const id = sequence.current
    setRollback({ ...rollback, busy: true })
    try {
      const created = await client.createRelease({
        requestId: makeRequestId(),
        releaseGroup: item.releaseGroup,
        baseRevision,
        selections: item.selections,
      })
      if (id !== sequence.current) return
      setRollback({ id: item.id, busy: false, published: created.id })
      onPublished?.(created)
      await refresh()
    } catch (err) {
      if (id !== sequence.current) return
      setRollback({
        id: item.id,
        busy: false,
        error: err instanceof AdminAPIError && err.status === 422
          ? `422 dependency_unsatisfied: publish rejected the rollback selection.`
          : err instanceof Error ? err.message : 'Rollback publish failed.',
      })
    }
  }

  return (
    <div className="stack gap-4" data-testid="release-history">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <label className="stack gap-1 text-sm">
          <span className="font-medium text-slate-700">Release group</span>
          <select className="input" value={group} onChange={(event) => { sequence.current++; setItems([]); setGroup(event.target.value); setExpanded(null); setRollback(null) }}>
            {(groups.length ? groups.map((g) => g.releaseGroup) : [group]).map((name) => (
              <option key={name} value={name}>{name}</option>
            ))}
          </select>
        </label>
        <button type="button" className="btn" onClick={() => void refresh()} disabled={loading}>Refresh history</button>
      </div>
      <p className="muted text-xs">This page shows up to 50 releases. Earlier records may be omitted.</p>
      <p className="muted text-xs" data-testid="release-current-plan">
        Current plan: revision <code>{baseRevision || 'unknown'}</code> · {liveGroup?.converged == null ? 'application unknown' : liveGroup.converged ? 'converged' : 'not converged'}
        {current ? ` · ${current.length} declaration(s) in the current selection` : ''}.
      </p>
      {error ? <p className="banner banner-error" role="alert">{error}</p> : null}
      {loading ? (
        <p className="muted flex items-center gap-2 text-sm"><LoaderCircle size={16} className="animate-spin" aria-hidden="true" /> Loading…</p>
      ) : (
        <div className="overflow-x-auto">
          <table className="w-full min-w-[900px] text-left text-sm">
            <thead>
              <tr className="border-b border-slate-200 text-xs font-semibold tracking-wide text-slate-500 uppercase">
                <th className="py-2 pr-3">Release ID</th>
                <th className="py-2 pr-3">Committed</th>
                <th className="py-2 pr-3">State</th>
                <th className="py-2 pr-3">Revision</th>
                <th className="py-2 pr-3">Digest</th>
                <th className="py-2">Actions</th>
              </tr>
            </thead>
            <tbody>
              {items.map((item) => {
                const isExpanded = expanded === item.id
                const state = rollback?.id === item.id ? rollback : null
                return (
                  <ReleaseRow
                    key={item.id}
                    item={item}
                    expanded={isExpanded}
                    current={current}
                    baseRevision={baseRevision}
                    converged={liveGroup?.converged}
                    canRollback={canRollback}
                    rollback={state}
                    onToggle={() => setExpanded(isExpanded ? null : item.id)}
                    onPreview={() => void previewRollback(item)}
                    onPublish={() => void publishRollback(item)}
                  />
                )
              })}
            </tbody>
          </table>
          {!error && items.length === 0 ? <p className="muted mt-3 text-sm">No releases returned on this page.</p> : null}
        </div>
      )}
    </div>
  )
}

type RollbackState = { id: string; preview?: PreviewResponse; busy: boolean; error?: string; published?: string } | null

function ReleaseRow({
  item, canRollback, expanded, current, baseRevision, converged, rollback, onToggle, onPreview, onPublish,
}: {
  item: ReleaseHistoryItem
  canRollback: boolean
  expanded: boolean
  current: ResourceSelection[] | null
  baseRevision: string
  converged?: boolean
  rollback: RollbackState
  onToggle: () => void
  onPreview: () => void
  onPublish: () => void
}) {
  const selections = item.selections ?? []
  return (
    <>
      <tr className="border-b border-slate-100" data-testid={`release-row-${item.id}`}>
        <td className="py-2 pr-3 font-mono text-xs">{item.id}</td>
        <td className="py-2 pr-3 text-xs">{item.committedAt ? new Date(item.committedAt).toLocaleString() : '—'}</td>
        <td className="py-2 pr-3"><span className={`badge ${/converged|committed/i.test(item.state) ? 'badge-ready' : 'badge-pending'}`}>{item.state}</span></td>
        <td className="py-2 pr-3 font-mono text-xs">{item.candidateRevision}</td>
        <td className="py-2 pr-3 font-mono text-xs">{item.planDigest}</td>
        <td className="py-2">
          <div className="flex flex-wrap gap-2">
            <button type="button" className="btn btn-secondary text-xs" data-testid={`expand-release-${item.id}`} onClick={onToggle}>
              {expanded ? 'Hide details' : 'Details'}
            </button>
            <button
              type="button"
              className="btn btn-ghost text-xs"
              data-testid={`rollback-${item.id}`}
              disabled={!canRollback || !selections.length || rollback?.busy}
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
            <div className="stack gap-2 text-xs">
              <div data-testid={`release-selections-${item.id}`}>
                <p className="font-semibold">Selections at this release ({selections.length})</p>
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
                <p className="muted">
                  Live revision <code>{baseRevision || 'unknown'}</code> · {converged == null ? 'application unknown' : converged ? 'converged' : 'not converged'} ·
                  this release <code>{item.candidateRevision}</code> · digest <code>{item.planDigest}</code>
                </p>
                {current ? <SelectionComparison history={selections} current={current} /> : <p className="muted">Current selection is not available in this view.</p>}
              </div>
              {rollback?.error ? (
                <p className="banner banner-error" role="alert" data-testid={rollback.error.includes('422 dependency_unsatisfied') ? 'rollback-422' : undefined}>
                  {rollback.error}
                </p>
              ) : null}
              {rollback?.preview ? (
                <div className="rounded-lg border border-slate-200 bg-white p-3" data-testid={`rollback-preview-${item.id}`}>
                  <p className="font-semibold">Preview approved for rollback selection</p>
                  <p className="muted">
                    {formatIssues(rollback.preview.issues ?? []).join(' ') || 'No blocking issues. Publish creates a new revision; the old record is unchanged.'}
                  </p>
                  <button type="button" className="btn btn-primary mt-2" data-testid={`publish-rollback-${item.id}`} disabled={rollback.busy} onClick={onPublish}>
                    <Send size={14} aria-hidden="true" /> Publish rollback (new revision)
                  </button>
                </div>
              ) : null}
              {rollback?.published ? <p className="ok" role="status" data-testid={`rollback-published-${item.id}`}>Published rollback release {rollback.published}.</p> : null}
            </div>
          </td>
        </tr>
      ) : null}
    </>
  )
}

function SelectionComparison({ history, current }: { history: ResourceSelection[]; current: ResourceSelection[] }) {
  const key = (selection: ResourceSelection) => `${selection.namespace}/${selection.kind}/${selection.name}`
  const currentByKey = new Map(current.map((selection) => [key(selection), selection]))
  const historyByKey = new Map(history.map((selection) => [key(selection), selection]))
  const onlyHistory = history.filter((selection) => !currentByKey.has(key(selection)))
  const onlyCurrent = current.filter((selection) => !historyByKey.has(key(selection)))
  const changed = history.filter((selection) => {
    const other = currentByKey.get(key(selection))
    return other && other.revision !== selection.revision
  })
  return (
    <div className="stack gap-1">
      <p>Removed since this release: {onlyHistory.length ? onlyHistory.map(key).join(', ') : '—'}</p>
      <p>Added since this release: {onlyCurrent.length ? onlyCurrent.map(key).join(', ') : '—'}</p>
      <p>Revision changed: {changed.length ? changed.map((selection) => `${key(selection)} ${selection.revision} → ${currentByKey.get(key(selection))?.revision}`).join(', ') : '—'}</p>
    </div>
  )
}

function safeSelections(build: () => ResourceSelection[]): ResourceSelection[] | null {
  try {
    return build()
  } catch {
    return null
  }
}

function makeRequestId(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  return `rollback-${Array.from(bytes, (byte) => byte.toString(16).padStart(2, '0')).join('')}`
}
