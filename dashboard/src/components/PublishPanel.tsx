import { useState } from 'react'
import { ClipboardCheck, RefreshCw, Send } from 'lucide-react'
import type { PreviewResponse, Release, Status } from '../api/types'
import { describePublishReadiness, getReleaseGroups } from '../lib/release'
import { validateReleaseRequest, type FieldError } from '../lib/validation'
import { DiffView } from './DiffView'
import { MemberStatus } from './MemberStatus'

export interface PublishPanelProps {
  status?: Status | null
  release?: Release | null
  onPreview: (input: { releaseGroup: string; baseRevision: string }) => Promise<PreviewResponse>
  onPublish: (input: {
    requestId: string
    releaseGroup: string
    baseRevision: string
  }) => Promise<Release>
  onRefreshRelease: (id: string) => Promise<Release>
}

export function PublishPanel({
  status,
  release,
  onPreview,
  onPublish,
  onRefreshRelease,
}: PublishPanelProps) {
  const [generatedRequestId, setGeneratedRequestId] = useState(makeRequestId)
  const [requestIdOverride, setRequestIdOverride] = useState<string>()
  const [selectedGroup, setSelectedGroup] = useState<string>()
  const [baseOverride, setBaseOverride] = useState<string>()
  const [preview, setPreview] = useState<PreviewResponse | null>(null)
  const [current, setCurrent] = useState<Release | null>(release ?? null)
  const [errors, setErrors] = useState<FieldError[]>([])
  const [message, setMessage] = useState<{ text: string; tone: 'ok' | 'warn' | 'error' } | null>(null)
  const [busy, setBusy] = useState(false)

  const groups = getReleaseGroups(status)
  const group = groups.find((g) => g.releaseGroup === selectedGroup) ??
    (selectedGroup === undefined && groups.length === 1 ? groups[0] : undefined)
  const releaseGroup = group?.releaseGroup ?? ''
  const baseRevision = baseOverride ?? group?.desiredRevision ?? ''
  const requestId = requestIdOverride ?? generatedRequestId
  const readiness = describePublishReadiness(current ?? undefined, status ?? undefined)

  async function handlePreview() {
    if (!group) return
    setBusy(true)
    setMessage(null)
    setPreview(null)
    try {
      const result = await onPreview({ releaseGroup, baseRevision })
      setPreview(result)
    } catch (err) {
      setMessage({ text: err instanceof Error ? err.message : 'Preview failed.', tone: 'error' })
    } finally {
      setBusy(false)
    }
  }

  async function handlePublish() {
    if (!group) return
    const fieldErrors = validateReleaseRequest({ requestId, releaseGroup, baseRevision })
    setErrors(fieldErrors)
    if (fieldErrors.length) return
    setBusy(true)
    setMessage(null)
    try {
      const created = await onPublish({ requestId, releaseGroup, baseRevision })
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
    <div className="grid min-w-0 items-start gap-5 lg:grid-cols-[minmax(0,1.3fr)_minmax(320px,1fr)]" data-testid="publish-panel">
      <div className="min-w-0 space-y-5">
        <section className="panel panel-body" aria-labelledby="prepare-title" aria-busy={busy}>
          <div>
            <h2 id="prepare-title">Release configuration</h2>
            <p className="muted mt-1">Choose a group to review and publish its declarations.</p>
          </div>
          <label>
            Release group
            <select
              value={releaseGroup}
              disabled={busy || groups.length === 0}
              onChange={(e) => {
                setSelectedGroup(e.target.value || undefined)
                setPreview(null)
              }}
            >
              <option value="">Select a release group</option>
              {groups.map((g) => <option value={g.releaseGroup} key={g.releaseGroup}>{g.releaseGroup}</option>)}
            </select>
          </label>
          <div className="grid-2">
            <label>
              Base revision
              <input
                className="font-mono"
                value={baseRevision}
                disabled={busy || !group}
                placeholder={group?.desiredRevision === '' ? 'No committed revision yet' : undefined}
                onChange={(e) => {
                  setBaseOverride(e.target.value)
                  setPreview(null)
                }}
              />
            </label>
            <label>
              Request ID
              <input className="font-mono" value={requestId} disabled={busy} onChange={(e) => setRequestIdOverride(e.target.value)} />
            </label>
          </div>
          {baseOverride !== undefined ? (
            <button type="button" className="btn" disabled={busy || !group} onClick={() => {
              setBaseOverride(undefined)
              setPreview(null)
            }}>
              Use current revision
            </button>
          ) : null}
          {errors.map((err) => (
            <p key={err.field} className="error" role="alert" data-testid="validation-error">
              {err.field}: {err.message}
            </p>
          ))}
          <div className="flex flex-wrap gap-2 border-t border-slate-200 pt-4">
            <button type="button" className="btn" disabled={busy || !group} onClick={handlePreview}>
              <ClipboardCheck size={16} aria-hidden="true" /> Preview
            </button>
            <button type="button" className="btn btn-primary" disabled={busy || !group} onClick={handlePublish} data-testid="publish-button">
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
  )
}

function makeRequestId(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  return `dashboard-${Array.from(bytes, (byte) => byte.toString(16).padStart(2, '0')).join('')}`
}
