import { useFormCopy } from '../formCopy'
import { denied, queryFailure } from '../../lib/availability'
import { useCallback, useLayoutEffect, useRef, useState, type FormEvent } from 'react'
import { LoaderCircle, ShieldAlert } from 'lucide-react'
import type { AdminClient } from '../../api/client'
import type { RevocationRecord, RevocationRequest, Status } from '../../api/types'
import { EditorDialog } from '../EditorDialog'
import { getReleaseGroups } from '../../lib/release'

export interface RevocationsPanelProps {
  client: AdminClient
  status: Status
  /** Optional credential / plugin version IDs offered in the create dialog and inline entry. */
  versionOptions?: string[]
  /** Prefill and open the create dialog (e.g. from a credential row action). */
  initialVersionId?: string
  /** Hook for a credential-list inline entry: notified with the version when a revocation is opened. */
  onCreateFromCredential?: (versionId: string) => void
}

export function RevocationsPanel({
  client,
  status,
  versionOptions,
  initialVersionId,
  onCreateFromCredential,
}: RevocationsPanelProps) {
  const { copy, known } = useFormCopy()
  const groups = getReleaseGroups(status)
  const [group, setGroup] = useState(groups[0]?.releaseGroup ?? 'default')
  const canCreate = client.can?.('revocations.create', undefined, group) !== false
  const [watermark, setWatermark] = useState<number>()
  const [records, setRecords] = useState<RevocationRecord[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [creating, setCreating] = useState(canCreate && Boolean(initialVersionId))
  const [busy, setBusy] = useState(false)
  const [formError, setFormError] = useState<string | null>(null)
  const [versionId, setVersionId] = useState(initialVersionId ?? versionOptions?.[0] ?? '')
  const [kind, setKind] = useState<'credential' | 'plugin'>('credential')
  const [reason, setReason] = useState('')
  const [cancelInFlight, setCancelInFlight] = useState(false)

  const sequence = useRef(0)
  const refresh = useCallback(async () => {
    const id = ++sequence.current
    setLoading(true)
    setRecords([])
    setWatermark(undefined)
    setError(null)
    try {
      const list = await client.listRevocations(group)
      if (id !== sequence.current) return
      setWatermark(list.watermark)
      setRecords(list.records ?? [])
    } catch (err) {
      if (id === sequence.current) setError(queryFailure(err))
    } finally {
      if (id === sequence.current) setLoading(false)
    }
  }, [client, group])

  useLayoutEffect(() => {
    const generation = sequence
    void refresh()
    return () => { generation.current++ }
  }, [refresh])

  function openCreate(nextVersionId?: string) {
    const chosen = nextVersionId ?? versionOptions?.[0] ?? ''
    setVersionId(chosen)
    setKind('credential')
    setReason('')
    setCancelInFlight(false)
    setFormError(null)
    setCreating(true)
    if (nextVersionId) onCreateFromCredential?.(nextVersionId)
  }

  async function submitCreate(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (busy || !canCreate) return
    setFormError(null)
    const trimmed = versionId.trim()
    if (!trimmed) {
      setFormError(copy("versionId is required (namespace/name@version)."))
      return
    }
    setBusy(true)
    try {
      const request: RevocationRequest = {
        requestId: makeRequestId(),
        releaseGroup: group,
        kind,
        versionId: trimmed,
        cancelInFlight,
        ...(reason.trim() ? { reason: reason.trim() } : {}),
      }
      await client.createRevocation(request)
      setCreating(false)
      setReason('')
      await refresh()
    } catch (err) {
      setFormError(err instanceof Error ? err.message : copy("Revocation failed."))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="stack gap-4" data-testid="revocations">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <p className="muted text-sm">
          {copy("Active credential and plugin version revocations for release group")} <strong>{group}</strong> · {copy("Watermark")}:{' '}
          <span data-testid="revocation-watermark">{watermark ?? '—'}</span>.
          <br />
          <span className="text-xs">{copy("Created by is derived from the authorized session subject; only version IDs and reasons are shown.")}</span>
        </p>
        <div className="flex flex-wrap items-center gap-2">
          <label className="stack min-w-0 max-w-full gap-1 text-xs">
            <span className="font-medium text-slate-700">{copy("Release group")}</span>
            <select className="input" value={group} onChange={(event) => setGroup(event.target.value)} aria-label={copy("Release group")}>
              {(groups.length ? groups.map((item) => item.releaseGroup) : [group]).map((name) => (
                <option key={name} value={name}>{name}</option>
              ))}
            </select>
          </label>
          <button type="button" className="btn btn-danger" disabled={!canCreate} data-testid="open-revocation-dialog" onClick={() => openCreate()}>
            <ShieldAlert size={15} aria-hidden="true" /> {copy("Create revocation")}
          </button>
        </div>
      </div>

      {canCreate && versionOptions?.length ? (
        <section className="panel panel-body" data-testid="credential-revocation-entry">
          <h2 className="text-sm font-semibold">{copy("Quick revoke a known version")}</h2>
          <div className="mt-2 flex flex-wrap items-center gap-2">
            <select
              className="input max-w-md font-mono text-xs"
              aria-label={copy("Credential or plugin version")}
              value={versionOptions.includes(versionId) ? versionId : versionOptions[0]}
              onChange={(event) => setVersionId(event.target.value)}
              data-testid="inline-revocation-version"
            >
              {versionOptions.map((option) => <option key={option} value={option}>{option}</option>)}
            </select>
            <button
              type="button"
              className="btn btn-danger"
              data-testid="inline-create-revocation"
              onClick={() => openCreate(versionOptions.includes(versionId) ? versionId : versionOptions[0])}
            >
              {copy("Revoke this version")}
            </button>
          </div>
          <p className="muted mt-2 text-xs">{copy("Only version IDs are shown; credential material is never read back or echoed.")}</p>
        </section>
      ) : null}

      {error && <p className="banner banner-error" role="alert">{known(error)}
        {error !== denied && <button className="btn" onClick={() => void refresh()}>{copy("Retry revocations")}</button>}
      </p>}
      {loading ? (
        <p className="muted flex items-center gap-2 text-sm"><LoaderCircle size={16} className="animate-spin" aria-hidden="true" /> {copy("Loading…")}</p>
      ) : (
        <div className="overflow-x-auto" role="region" tabIndex={0} aria-label={copy("Version ID")}>
          <table className="w-full min-w-[980px] text-left text-sm" data-testid="revocations-table">
            <thead>
              <tr className="border-b border-slate-200 text-xs font-semibold tracking-wide text-slate-500 uppercase">
                <th className="py-2 pr-3">{copy("Watermark")}</th>
                <th className="py-2 pr-3">{copy("Kind")}</th>
                <th className="py-2 pr-3">{copy("Version ID")}</th>
                <th className="py-2 pr-3">{copy("Cancel in-flight")}</th>
                <th className="py-2 pr-3">{copy("Created at")}</th>
                <th className="py-2 pr-3">{copy("Revoked at")}</th>
                <th className="py-2 pr-3">{copy("Created by")}</th>
                <th className="py-2">{copy("Reason")}</th>
              </tr>
            </thead>
            <tbody>
              {records.map((row) => (
                <tr key={`${row.versionId}-${row.watermark}`} className="border-b border-slate-100" data-testid={`revocation-row-${row.watermark}`}>
                  <td className="py-2 pr-3 font-mono text-xs">{row.watermark}</td>
                  <td className="py-2 pr-3">{row.kind}</td>
                  <td className="py-2 pr-3 font-mono text-xs">{row.versionId}</td>
                  <td className="py-2 pr-3">{row.cancelInFlight ? copy("Yes") : copy("No")}</td>
                  <td className="py-2 pr-3 text-xs">{formatTime(row.createdAt)}</td>
                  <td className="py-2 pr-3 text-xs">{formatTime(row.revokedAt)}</td>
                  <td className="py-2 pr-3 text-xs">{row.createdBy || '-'}</td>
                  <td className="py-2 text-xs">{row.reason || '-'}</td>
                </tr>
              ))}
            </tbody>
          </table>
          {!error && watermark != null && records.length === 0 ? <p className="muted mt-3 text-sm">{copy("No records returned at this watermark.")}</p> : null}
        </div>
      )}

      <EditorDialog
        open={creating}
        title={copy("Create revocation")}
        subtitle={copy("Revokes a credential or plugin version immediately. This cannot be undone by publish rollback.")}
        danger
        busy={busy}
        primaryLabel={copy("Revoke")}
        onSubmit={submitCreate}
        onClose={() => { if (!busy) setCreating(false) }}
        testId="revocation-editor"
      >
        {formError ? <p className="error" role="alert">{formError}</p> : null}
        <fieldset className="stack gap-3" disabled={busy}>
          <label className="stack gap-1 text-sm">
            <span className="font-medium">{copy("Kind")}</span>
            <select className="input" value={kind} onChange={(event) => setKind(event.target.value as 'credential' | 'plugin')} data-testid="field-revocation-kind">
              <option value="credential">{copy("Credential")}</option>
              <option value="plugin">{copy("Plugin version")}</option>
            </select>
          </label>
          <label className="stack gap-1 text-sm">
            <span className="font-medium">{copy("Version ID")}</span>
            {canCreate && versionOptions?.length ? (
              <select
                className="input font-mono text-xs"
                data-testid="field-revocation-version-id"
                value={versionId}
                onChange={(event) => setVersionId(event.target.value)}
              >
                {versionOptions.map((option) => <option key={option} value={option}>{option}</option>)}
              </select>
            ) : (
              <input
                className="input font-mono text-xs"
                data-testid="field-revocation-version-id"
                value={versionId}
                placeholder="default/my-cred@v1"
                onChange={(event) => setVersionId(event.target.value)}
              />
            )}
          </label>
          <label className="stack gap-1 text-sm">
            <span className="font-medium">{copy("Reason")}</span>
            <textarea
              className="input"
              rows={3}
              data-testid="field-revocation-reason"
              value={reason}
              placeholder={copy("Why this version is being revoked")}
              onChange={(event) => setReason(event.target.value)}
            />
          </label>
          <label className="flex items-center gap-2 text-sm">
            <input type="checkbox" checked={cancelInFlight} onChange={(event) => setCancelInFlight(event.target.checked)} data-testid="field-revocation-cancel" />
            {copy("Cancel in-flight requests")}
          </label>
        </fieldset>
      </EditorDialog>
    </div>
  )
}

function formatTime(value?: string): string {
  if (!value) return '-'
  const parsed = Date.parse(value)
  return Number.isFinite(parsed) ? new Date(parsed).toLocaleString() : value
}

function makeRequestId(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  return `revocation-${Array.from(bytes, (byte) => byte.toString(16).padStart(2, '0')).join('')}`
}
