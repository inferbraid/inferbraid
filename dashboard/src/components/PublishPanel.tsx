import { ReleaseLink } from './releases/ReleaseLink'
import { useLayoutEffect, useState, type ReactNode } from 'react'
import { ArrowUpRight, ClipboardCheck, RefreshCw, Send, TerminalSquare } from 'lucide-react'
import type { PreviewRequest, PreviewResponse, ReleaseRequest, Release, ResourceSelection, Status } from '../api/types'
import type { AdminClient } from '../api/client'
import { describePublishReadiness, getReleaseGroups } from '../lib/release'
import { ManagedSelectionError } from '../lib/snapshot'
import { denied, managed, ReleaseIntentContext, useReleaseIntent } from './releases/useReleaseIntent'
import { DiffView } from './DiffView'
import { ReleaseHistoryTab } from './releases/ReleaseHistoryTab'

export type PublishNextView = 'models' | 'explain'
export type PublishTab = 'publish' | 'history'

export interface PublishPanelProps {
  status?: Status | null
  release?: Release | null
  onPreview: (input: PreviewRequest) => Promise<PreviewResponse>
  onPublish: (input: ReleaseRequest) => Promise<Release>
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
  const [selectedGroup, setSelectedGroup] = useState<string>()
  const intent = useReleaseIntent(client)
  const groups = getReleaseGroups(status).filter(group => group.releaseGroup)
  const group = groups.find((g) => g.releaseGroup === selectedGroup) ??
    (selectedGroup === undefined && groups.length === 1 ? groups[0] : undefined)
  const releaseGroup = group?.releaseGroup ?? ''
  const baseRevision = group?.desiredRevision ?? ''
  const restricted = !publishAllowed || (!!group && previewOnly?.(releaseGroup) === true)
  let selections: ResourceSelection[] = []
  let problem = ''
  if (group) {
    try {
      selections = buildSelections(releaseGroup)
    } catch (error) {
      problem = error instanceof ManagedSelectionError ? managed : 'No entries or unresolved L1 Select. Refresh the draft selection.'
    }
  }
  const { invalidate } = intent
  const signature = JSON.stringify([releaseGroup, baseRevision, selections, restricted, problem])
  useLayoutEffect(() => {
    if (tab === 'publish') invalidate()
  }, [signature, tab, invalidate, client])

  const { busy, lock, pending, result, message, error } = intent
  const current = result?.releaseGroup === releaseGroup ? result :
    !error && !pending && !busy && !lock && release?.releaseGroup === releaseGroup ? release : undefined
  const readiness = describePublishReadiness(current, status ?? undefined)
  const hasBase = typeof group?.desiredRevision === 'string'
  const canPublish = !!lock && hasBase && !restricted && !problem
  const preview = lock ? { issues: null, diff: { candidateRevision: lock.candidateRevision, selected: lock.input.selections } } : null
  const blocked = !!busy || !!pending || error === denied
  const canCheck = pending && pending.releaseGroup === releaseGroup
  if (error === denied && tab === 'publish') return <p role="alert" className="error">{denied}</p>

  return (
    <ReleaseIntentContext.Provider value={intent}>
    <div className="stack gap-5" data-testid="publish-panel">
      <div className="flex flex-wrap gap-5 border-b border-slate-200" role="tablist" aria-label="Releases">
        <button
          type="button"
          disabled={busy || !!pending}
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
          disabled={busy || !!pending}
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
              Review the draft versions before publishing. Check convergence after submission.
            </p>
          </div>
          <div className={unpublishedEdits ? 'warn' : group?.desiredRevision ? 'ok' : 'banner'} data-testid="publish-state">
            {group?.desiredRevision ? (
              <p>
                Desired revision for <strong>{group.releaseGroup}</strong> is{' '}
                <code title={group.desiredRevision}>{shortRevision(group.desiredRevision)}</code>
                {' · '}{group.converged == null ? 'application unknown' : group.converged ? 'converged' : 'not converged'}.
              </p>
            ) : (
              <p>{group ? 'No desired revision reported.' : 'Select an authorized release group.'}</p>
            )}
            {unpublishedEdits && !pending ? (
              <p className="mt-1">You changed drafts after the last publish. They are not live until you publish again.</p>
            ) : null}
            {current ? (
              <p className="mt-1">
                <ReleaseLink {...current} /> Last publish this session: <strong>{current.state}</strong>, plan{' '}
                <code title={current.candidateRevision}>{shortRevision(current.candidateRevision)}</code>.
              </p>
            ) : null}
          </div>
          <label>
            Release group
            <select
              value={releaseGroup}
              disabled={busy || !!canCheck || groups.length === 0}
              onChange={(e) => {
                setSelectedGroup(e.target.value || undefined)
              }}
            >
              <option value="">Select a release group</option>
              {groups.map((g) => <option value={g.releaseGroup} key={g.releaseGroup}>{g.releaseGroup}</option>)}
            </select>
          </label>
          <details className="rounded-lg border border-slate-200 px-3 py-2">
            <summary>Advanced identifiers</summary>
            <label>Base revision<input readOnly value={baseRevision} /></label>
            <label>Request ID<input readOnly value={lock?.input.requestId ?? (canCheck ? pending.requestId : current?.requestId) ?? ''} /></label>
          </details>
          {problem && !pending ? <p className="warn" role="status" data-testid="publish-message">{problem}</p> : null}
          <div className="flex flex-wrap gap-2 border-t border-slate-200 pt-4">
            <button type="button" className="btn" disabled={blocked || !hasBase || !!problem} onClick={() => intent.preview(releaseGroup, baseRevision, selections, onPreview, restricted)}>
              <ClipboardCheck size={16} aria-hidden="true" /> Preview
            </button>
            <button
              type="button"
              className="btn btn-primary"
              disabled={blocked || !canPublish}
              onClick={() => intent.publish(onPublish)}
              data-testid="publish-button"
            >
              <Send size={15} aria-hidden="true" /> Publish
            </button>
          </div>
          {(message || error) && (!problem || pending) ? (
            <p className={error ? 'error' : 'banner'} role={error ? 'alert' : 'status'} data-testid="publish-message">
              {pending && !canCheck ? 'Select the original group to check the pending result.' : error || message}
            </p>
          ) : null}
          {canCheck ? <button className="btn" disabled={busy} onClick={() => intent.lookup()}>Check original request</button> : null}
        </section>
        {preview ? <div className="panel panel-body"><DiffView preview={preview} /></div> : null}
      </div>
      <div className="min-w-0 space-y-5">
        <section className="panel panel-body" aria-labelledby="rollout-title" aria-busy={busy}>
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h2 id="rollout-title">Rollout status</h2>
            <button type="button" className="btn" disabled={busy || !current || !client} onClick={() => intent.lookup(current)}>
              <RefreshCw size={15} aria-hidden="true" /> Refresh release
            </button>
          </div>
          <p data-testid="convergence-banner" className={readiness.ready ? 'ok' : current ? 'warn' : 'muted'} aria-live="polite">
            {pending ? 'Waiting for the original release result.' : readiness.reason}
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
    </ReleaseIntentContext.Provider>
  )
}

function shortRevision(revision: string): string {
  if (revision.length <= 18) return revision
  return `${revision.slice(0, 12)}…${revision.slice(-4)}`
}
