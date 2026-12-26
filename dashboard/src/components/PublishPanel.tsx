import { useEffect, useState, type ReactNode } from 'react'
import { ArrowUpRight, ClipboardCheck, RefreshCw, Send, TerminalSquare } from 'lucide-react'
import type { PreviewResponse, Release, ResourceSelection, Status } from '../api/types'
import { AdminAPIError, type AdminClient } from '../api/client'
import { describePublishReadiness, getReleaseGroups } from '../lib/release'
import { blockingIssues, formatIssues, validateReleaseRequest, type FieldError } from '../lib/validation'
import { DiffView } from './DiffView'
import { MemberStatus } from './MemberStatus'
import { ReleaseHistoryTab } from './releases/ReleaseHistoryTab'

export type PublishNextView = 'models' | 'explain'
export type PublishTab = 'publish' | 'history'

export interface PublishPanelProps {
  status?: Status | null
  release?: Release | null
  onPreview: (input: {
    releaseGroup: string
    baseRevision: string
    selections: ResourceSelection[]
  }) => Promise<PreviewResponse>
  onPublish: (input: {
    requestId: string
    releaseGroup: string
    baseRevision: string
    selections: ResourceSelection[]
  }) => Promise<Release>
  onRefreshRelease: (id: string) => Promise<Release>
  publishAllowed?: boolean
  previewOnly?: (releaseGroup: string) => boolean
  buildSelections: (releaseGroup: string) => ResourceSelection[]
  /** True after a draft write in this session that has not been published yet. */
  unpublishedEdits?: boolean
  /** Post-convergence navigation to Models Hub ('models') or Playground ('explain'). */
  onOpenView?: (view: PublishNextView) => void
  /** Admin client for the built-in History & Rollback tab. */
  client?: AdminClient
  /** Optional externally composed history tab (App may compose the page itself). */
  historyTab?: ReactNode
  /** Controlled tab API for App composition. */
  activeTab?: PublishTab
  onTabChange?: (tab: PublishTab) => void
}

export function PublishPanel({
  status,
  release,
  onPreview,
  onPublish,
  onRefreshRelease,
  buildSelections,
  publishAllowed = true,
  previewOnly,
  unpublishedEdits = false,
  onOpenView,
  client,
  historyTab,
  activeTab,
  onTabChange,
}: PublishPanelProps) {
  const [internalTab, setInternalTab] = useState<PublishTab>('publish')
  const tab = activeTab ?? internalTab
  function selectTab(next: PublishTab) {
    if (onTabChange) onTabChange(next)
    else setInternalTab(next)
  }
  const [generatedRequestId, setGeneratedRequestId] = useState(makeRequestId)
  const [requestIdOverride, setRequestIdOverride] = useState<string>()
  const [selectedGroup, setSelectedGroup] = useState<string>()
  const [baseOverride, setBaseOverride] = useState<string>()
  const [preview, setPreview] = useState<PreviewResponse | null>(null)
  const [lockedSelections, setLockedSelections] = useState<ResourceSelection[] | null>(null)
  const [lockSignature, setLockSignature] = useState<string>()
  const [current, setCurrent] = useState<Release | null>(release ?? null)
  const [errors, setErrors] = useState<FieldError[]>([])
  const [message, setMessage] = useState<{ text: string; tone: 'ok' | 'warn' | 'error' } | null>(null)
  const [busy, setBusy] = useState(false)

  // Poll non-terminal releases automatically so operators see convergence without manual clicks.
  useEffect(() => {
    const id = current?.id
    const state = (current?.state ?? '').toLowerCase()
    if (!id || !state || state === 'converged' || state === 'failed' || state === 'aborted') {
      return
    }
    let cancelled = false
    let polls = 0
    const timer = window.setInterval(() => {
      polls += 1
      if (polls > 20 || cancelled) {
        window.clearInterval(timer)
        return
      }
      void onRefreshRelease(id).then((next) => {
        if (cancelled) return
        setCurrent(next)
        const nextState = (next.state ?? '').toLowerCase()
        if (nextState === 'converged') {
          setMessage({ text: `Publish ${next.id} converged.`, tone: 'ok' })
          window.clearInterval(timer)
        } else if (nextState === 'failed' || nextState === 'aborted') {
          setMessage({ text: `Publish ${next.id} ended in ${next.state}.`, tone: 'error' })
          window.clearInterval(timer)
        }
      }).catch(() => {
        window.clearInterval(timer)
      })
    }, 1000)
    return () => {
      cancelled = true
      window.clearInterval(timer)
    }
  }, [current?.id, current?.state, onRefreshRelease])

  const groups = getReleaseGroups(status)
  const group = groups.find((g) => g.releaseGroup === selectedGroup) ??
    (selectedGroup === undefined && groups.length === 1 ? groups[0] : undefined)
  const releaseGroup = group?.releaseGroup ?? ''
  const baseRevision = baseOverride ?? group?.desiredRevision ?? ''
  const requestId = requestIdOverride ?? generatedRequestId
  const readiness = describePublishReadiness(current ?? undefined, status ?? undefined)
  let currentSignature = ''
  try {
    currentSignature = selectionSignature(releaseGroup, baseRevision, buildSelections(releaseGroup))
  } catch {
    // The selection builder throws for an unscoped status; Preview reports it.
    currentSignature = 'unavailable'
  }
  const previewStale = lockSignature !== undefined && lockSignature !== currentSignature
  const restricted = !publishAllowed || previewOnly?.(releaseGroup)
  const canPublish = Boolean(!restricted && group && lockedSelections && !previewStale)

  function clearPreviewLock() {
    setPreview(null)
    setLockedSelections(null)
    setLockSignature(undefined)
  }

  async function handlePreview() {
    if (!group) return
    setBusy(true)
    setMessage(null)
    clearPreviewLock()
    try {
      const selections = buildSelections(releaseGroup)
      const signature = selectionSignature(releaseGroup, baseRevision, selections)
      const result = await onPreview({ releaseGroup, baseRevision, selections })
      setPreview(result)
      const issues = blockingIssues(result.issues)
      if (issues.length) {
        setMessage({
          text: `Preview found blocking issues; Publish stays locked. ${formatIssues(issues).join(' ')}`,
          tone: 'error',
        })
        return
      }
      if (restricted) {
        setMessage({ text: publishAllowed ? 'Preview only. Publishing explicit L1 Select mounts is unavailable.' : 'Preview only. Request publish permission from your administrator.', tone: 'warn' })
        return
      }
      setLockedSelections(selections)
      setLockSignature(signature)
      setMessage({
        text: `Preview locked ${selections.length} declaration(s). Publish will reuse this exact selection.`,
        tone: 'ok',
      })
    } catch (err) {
      if (err instanceof AdminAPIError && err.status === 422) {
        const issues = formatIssues(err.api.issues)
        setMessage({
          text: issues.length ? `Preview rejected; Publish stays locked. ${issues.join(' ')}` : 'Preview rejected; Publish stays locked.',
          tone: 'error',
        })
      } else {
        setMessage({ text: err instanceof Error ? err.message : 'Preview failed.', tone: 'error' })
      }
    } finally {
      setBusy(false)
    }
  }

  async function handlePublish() {
    if (!group || restricted) return
    if (!lockedSelections || previewStale) {
      setMessage({
        text: previewStale
          ? 'Release group, base revision, or declarations changed. Run Preview again before Publish.'
          : 'Run Preview first to lock the release selection, then publish.',
        tone: 'warn',
      })
      return
    }
    const fieldErrors = validateReleaseRequest({ requestId, releaseGroup, baseRevision })
    setErrors(fieldErrors)
    if (fieldErrors.length) return
    setBusy(true)
    setMessage(null)
    try {
      const created = await onPublish({
        requestId,
        releaseGroup,
        baseRevision,
        selections: lockedSelections,
      })
      const issues = blockingIssues(created.issues)
      if (issues.length) {
        setMessage({
          text: `Publish response contained blocking issues; do not treat it as live. ${formatIssues(issues).join(' ')}`,
          tone: 'error',
        })
        return
      }
      setCurrent(created)
      if (requestIdOverride === undefined) setGeneratedRequestId(makeRequestId())
      if ((created.state ?? '').toLowerCase() !== 'converged') {
        setMessage({ text: `Publish accepted (${created.state}) but not converged. Member apply is incomplete — do not treat traffic as cut over.`, tone: 'warn' })
      } else {
        setMessage({ text: `Publish ${created.id} converged.`, tone: 'ok' })
      }
    } catch (err) {
      setMessage({ text: err instanceof Error ? err.message : 'Publish failed.', tone: 'error' })
    } finally {
      setBusy(false)
    }
  }

  async function handleRefresh() {
    if (!current) return
    setBusy(true)
    setMessage(null)
    try {
      const next = await onRefreshRelease(current.id)
      setCurrent(next)
    } catch (err) {
      setMessage({ text: err instanceof Error ? err.message : 'Refresh failed.', tone: 'error' })
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="stack gap-5" data-testid="publish-panel">
      <div className="flex flex-wrap gap-5 border-b border-slate-200" role="tablist" aria-label="Releases">
        <button
          type="button"
          role="tab"
          aria-selected={tab === 'publish'}
          data-testid="publish-tab-drafts"
          onClick={() => selectTab('publish')}
          className={`-mb-px border-b-2 px-1 pb-3 text-sm font-semibold transition-colors ${
            tab === 'publish' ? 'border-accent text-accent' : 'border-transparent text-slate-500 hover:text-slate-950'
          }`}
        >
          Drafts &amp; Publish
        </button>
        <button
          type="button"
          role="tab"
          aria-selected={tab === 'history'}
          data-testid="publish-tab-history"
          onClick={() => selectTab('history')}
          className={`-mb-px border-b-2 px-1 pb-3 text-sm font-semibold transition-colors ${
            tab === 'history' ? 'border-accent text-accent' : 'border-transparent text-slate-500 hover:text-slate-950'
          }`}
        >
          History &amp; Rollback
        </button>
      </div>
      {tab === 'history' ? (
        <div role="tabpanel" aria-label="History & Rollback">
          {historyTab ?? (client && status
            ? <ReleaseHistoryTab client={client} status={status} currentSelections={buildSelections} />
            : <p className="muted text-sm">Release history requires an Admin client.</p>)}
        </div>
      ) : (
      <div className="grid min-w-0 items-start gap-5 lg:grid-cols-[minmax(0,1.3fr)_minmax(320px,1fr)]" role="tabpanel" aria-label="Drafts & Publish">
      <div className="min-w-0 space-y-5">
        <section className="panel panel-body" aria-labelledby="prepare-title" aria-busy={busy}>
          <div>
            <h2 id="prepare-title">Publish drafts</h2>
            <p className="muted mt-1">
              Saving a resource does not publish it. Preview, then Publish, to make the current drafts live.
            </p>
          </div>
          <div className={unpublishedEdits ? 'warn' : group?.desiredRevision ? 'ok' : 'banner'} data-testid="publish-state">
            {group?.desiredRevision ? (
              <p>
                Live plan for <strong>{group.releaseGroup}</strong> is{' '}
                <code title={group.desiredRevision}>{shortRevision(group.desiredRevision)}</code>
                {' · '}{group.converged ? 'converged' : 'not converged'}.
              </p>
            ) : (
              <p>Nothing has been published for {releaseGroup || 'this gateway'} yet.</p>
            )}
            {unpublishedEdits ? (
              <p className="mt-1">You changed drafts after the last publish. They are not live until you publish again.</p>
            ) : (
              <p className="mt-1">No draft edits in this session are waiting to be published.</p>
            )}
            {current ? (
              <p className="mt-1">
                Last publish this session: <strong>{current.state}</strong>, plan{' '}
                <code title={current.candidateRevision}>{shortRevision(current.candidateRevision)}</code>.
              </p>
            ) : null}
          </div>
          <label>
            Release group
            <select
              value={releaseGroup}
              disabled={busy || groups.length === 0}
              onChange={(e) => {
                setSelectedGroup(e.target.value || undefined)
                clearPreviewLock()
              }}
            >
              <option value="">Select a release group</option>
              {groups.map((g) => <option value={g.releaseGroup} key={g.releaseGroup}>{g.releaseGroup}</option>)}
            </select>
          </label>
          <details className="rounded-lg border border-slate-200 px-3 py-2">
            <summary className="cursor-pointer font-medium">Advanced identifiers</summary>
            <div className="mt-3 grid gap-3">
              <p className="muted text-xs">Filled in automatically. Change these only to retry a known publish or pin an older base.</p>
              <label>
                Base revision
                <input
                  className="font-mono"
                  value={baseRevision}
                  disabled={busy || !group}
                  placeholder={group?.desiredRevision === '' ? 'No committed revision yet' : undefined}
                  onChange={(e) => {
                    setBaseOverride(e.target.value)
                    clearPreviewLock()
                  }}
                />
              </label>
              <label>
                Request ID
                <input className="font-mono" value={requestId} disabled={busy} onChange={(e) => setRequestIdOverride(e.target.value)} />
              </label>
              {baseOverride !== undefined ? (
                <button type="button" className="btn" disabled={busy || !group} onClick={() => {
                  setBaseOverride(undefined)
                  clearPreviewLock()
                }}>
                  Use current revision
                </button>
              ) : null}
            </div>
          </details>
          {errors.map((err) => (
            <p key={err.field} className="error" role="alert" data-testid="validation-error">
              {err.field}: {err.message}
            </p>
          ))}
          <div className="flex flex-wrap gap-2 border-t border-slate-200 pt-4">
            <button type="button" className="btn" disabled={busy || !group} onClick={handlePreview}>
              <ClipboardCheck size={16} aria-hidden="true" /> Preview
            </button>
            <button
              type="button"
              className="btn btn-primary"
              disabled={busy || !canPublish}
              onClick={handlePublish}
              data-testid="publish-button"
              title={restricted ? 'Preview only' : canPublish
                ? undefined
                : previewStale
                  ? 'Selection or base changed; preview again'
                  : 'Preview first to lock the selection'}
            >
              <Send size={15} aria-hidden="true" /> Publish
            </button>
          </div>
          {message ? (
            <p className={message.tone} role={message.tone === 'error' ? 'alert' : 'status'} data-testid="publish-message">
              {message.text}
            </p>
          ) : null}
        </section>
        <div className="panel panel-body"><DiffView preview={preview} /></div>
      </div>
      <div className="min-w-0 space-y-5">
        <section className="panel panel-body" aria-labelledby="rollout-title" aria-busy={busy}>
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h2 id="rollout-title">Rollout status</h2>
            <button type="button" className="btn" disabled={busy || !current} onClick={handleRefresh}>
              <RefreshCw size={15} aria-hidden="true" /> Refresh release
            </button>
          </div>
          <p data-testid="convergence-banner" className={readiness.ready ? 'ok' : current ? 'warn' : 'muted'} aria-live="polite">
            {readiness.reason}
          </p>
          {readiness.ready && onOpenView ? (
            <div className="stack gap-2" data-testid="post-publish-actions">
              <p className="muted text-xs">Verify the new plan end to end:</p>
              <div className="flex flex-wrap gap-2">
                <button type="button" className="btn" data-testid="go-models-hub" onClick={() => onOpenView('models')}>
                  <ArrowUpRight size={14} aria-hidden="true" /> Go to Models Hub to copy connect code
                </button>
                <button type="button" className="btn" data-testid="go-playground" onClick={() => onOpenView('explain')}>
                  <TerminalSquare size={14} aria-hidden="true" /> Go to Playground and send a test request
                </button>
              </div>
            </div>
          ) : null}
          {current ? <MemberStatus release={current} /> : null}
        </section>
        <section className="panel panel-body" aria-labelledby="groups-title">
          <h2 id="groups-title">Release groups</h2>
          {groups.length === 0 ? <p className="muted">No release groups reported by Admin.</p> : (
            <ul className="divide-y divide-slate-200">
              {groups.map((g) => (
                <li key={g.releaseGroup} className="py-2.5 first:pt-0 last:pb-0">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <p className="font-medium wrap-anywhere">{g.releaseGroup}</p>
                    <span className={`badge ${g.converged ? 'badge-ready' : 'badge-pending'}`}>{g.converged ? 'Converged' : 'Not converged'}</span>
                  </div>
                  <p className="muted mt-1 text-xs">Desired revision: {g.desiredRevision ? <code>{g.desiredRevision}</code> : 'None yet'}</p>
                </li>
              ))}
            </ul>
          )}
        </section>
      </div>
      </div>
      )}
    </div>
  )
}

function selectionSignature(
  releaseGroup: string, baseRevision: string, selections: ResourceSelection[],
): string {
  const ordered = [...selections].sort((a, b) =>
    [a.namespace, a.kind, a.name, a.revision].join('\x00').localeCompare(
      [b.namespace, b.kind, b.name, b.revision].join('\x00'),
    ),
  )
  return JSON.stringify({ releaseGroup, baseRevision, selections: ordered })
}

function shortRevision(revision: string): string {
  if (revision.length <= 18) return revision
  return `${revision.slice(0, 12)}…${revision.slice(-4)}`
}

function makeRequestId(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  return `dashboard-${Array.from(bytes, (byte) => byte.toString(16).padStart(2, '0')).join('')}`
}
