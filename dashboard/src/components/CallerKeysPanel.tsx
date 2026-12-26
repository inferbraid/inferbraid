import { useEffect, useRef, useState, type FormEvent } from 'react'
import {
  Check, Copy, KeySquare, Pencil, Plus, Power, RefreshCw, RotateCcw, Search, Trash2, X,
} from 'lucide-react'
import type { CallerKey, CallerKeyWrite, CallerKeyWriteResponse, TelemetryCallerKeyStat } from '../api/types'
import { AdminAPIError, type AdminClient } from '../api/client'
import { queryFailure } from '../lib/availability'
import { current, denied, expired, telemetryState } from '../lib/capabilities'
import { DeleteConfirm } from './DeleteConfirm'

export interface CallerKeysPanelProps {
  initialNamespace?: string
  initialGroup?: string
  canWrite?: boolean
  canDelete?: boolean
  callerKeys: CallerKey[]
  namespaces: string[]
  entriesByNamespace: Record<string, string[]>
  knownModels: string[]
  refreshing: boolean
  onRefresh: () => void
  onSave: (
    namespace: string,
    name: string,
    write: CallerKeyWrite,
    ifMatch?: string,
  ) => Promise<CallerKeyWriteResponse>
  onDelete: (namespace: string, name: string, ifMatch: string) => Promise<void>
  /** Optional read-only telemetry client for 24h / 7d per-subject stats. */
  client?: AdminClient
}

type StatsBySubject = Record<string, TelemetryCallerKeyStat>
type WindowResult = { items?: StatsBySubject; issue?: string }
type SubjectWindows = { day?: WindowResult; week?: WindowResult; issue?: string; note?: string }

export function CallerKeysPanel({
  callerKeys,
  initialNamespace = '',
  initialGroup = '',
  canWrite = true,
  canDelete = true,
  namespaces,
  entriesByNamespace,
  knownModels,
  refreshing,
  onRefresh,
  onSave,
  onDelete,
  client,
}: CallerKeysPanelProps) {
  const [query, setQuery] = useState('')
  const [statsTick, setStatsTick] = useState(0)
  const [group, setGroup] = useState(initialGroup)
  const [groupDraft, setGroupDraft] = useState(initialGroup)
  const [namespace, setNamespace] = useState(initialNamespace)
  const stats = useSubjectStats(client, callerKeys, namespace, group, statsTick)
  const [editing, setEditing] = useState<CallerKey | 'new' | null>(null)
  const [togglingKey, setTogglingKey] = useState<string | null>(null)
  const [toggleError, setToggleError] = useState<string | null>(null)
  const [deleteTarget, setDeleteTarget] = useState<CallerKey | null>(null)
  const [deleting, setDeleting] = useState(false)
  const [deleteError, setDeleteError] = useState<string | null>(null)

  const search = query.trim().toLowerCase()
  const visible = callerKeys.filter((item) => {
    if (namespace && item.meta.namespace !== namespace) return false
    if (!search) return true
    const haystack = [
      item.meta.namespace,
      item.meta.name,
      item.spec.subject,
      item.spec.description ?? '',
      item.spec.keyPrefix ?? '',
    ].join(' ').toLowerCase()
    return haystack.includes(search)
  })

  async function toggleEnabled(item: CallerKey) {
    if (!canWrite) return
    const id = `${item.meta.namespace}/${item.meta.name}`
    setTogglingKey(id)
    setToggleError(null)
    try {
      await onSave(
        item.meta.namespace,
        item.meta.name,
        {
          subject: item.spec.subject,
          attrs: item.spec.attrs,
          allowedModels: item.spec.allowedModels,
          allowedEntries: item.spec.allowedEntries,
          enabled: !item.spec.enabled,
          expiresAt: item.spec.expiresAt,
          description: item.spec.description,
        },
        item.meta.revision,
      )
    } catch (err) {
      setToggleError(err instanceof Error ? err.message : 'Failed to update key state.')
    } finally {
      setTogglingKey(null)
    }
  }

  async function confirmDelete() {
    if (!canDelete || !deleteTarget || deleting) return
    setDeleting(true)
    setDeleteError(null)
    try {
      await onDelete(deleteTarget.meta.namespace, deleteTarget.meta.name, deleteTarget.meta.revision)
      setDeleteTarget(null)
    } catch (err) {
      setDeleteError(err instanceof Error ? err.message : 'Delete failed.')
    } finally {
      setDeleting(false)
    }
  }

  return (
    <div className="stack gap-5" data-testid="caller-keys-panel">
      <section className="panel panel-body" data-testid="guide-caller-keys">
        <p>
          Caller API keys authenticate inbound inference requests across enabled Entries in the same namespace.
          Creating, editing, disabling, rotating, or deleting a key <strong>takes effect immediately</strong> — no Publish required.
          This is separate from <em>Upstream credentials</em> (which the gateway sends to model providers).
        </p>
      </section>

      {toggleError ? <p className="error" role="alert">{toggleError}</p> : null}

      <section className="panel min-w-0 overflow-hidden" aria-labelledby="caller-keys-title" aria-busy={refreshing}>
        <div className="p-4 sm:p-5">
          <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
            <h2 id="caller-keys-title">Caller API keys</h2>
            <div className="flex flex-wrap gap-2">
              <button type="button" className="btn" disabled={refreshing} onClick={() => { onRefresh(); setStatsTick((value) => value + 1) }}>
                <RefreshCw size={15} className={refreshing ? 'motion-safe:animate-spin' : undefined} aria-hidden="true" />
                {refreshing ? 'Refreshing…' : 'Refresh'}
              </button>
              <button
                type="button"
                className="btn btn-primary"
                disabled={!canWrite}
                data-testid="new-caller-key"
                onClick={() => setEditing('new')}
              >
                <Plus size={16} aria-hidden="true" /> New API key
              </button>
            </div>
          </div>
          {client && <div className="flex flex-wrap items-end gap-3 mb-3">
            <label>Namespace<select value={namespace} className="input" data-testid="stats-namespace"
              onChange={(event) => { setNamespace(event.target.value); setStatsTick((tick) => tick + 1) }}>
              <option value="">All visible namespaces</option>
              {namespaces.map((ns) => <option key={ns}>{ns}</option>)}
            </select></label>
            <label>Usage release group<input className="input" data-testid="stats-group" value={groupDraft}
              placeholder="All groups" onChange={(event) => setGroupDraft(event.target.value)} /></label>
            <button className="btn" data-testid="stats-apply" onClick={() => {
              setGroup(groupDraft.trim())
              setStatsTick((tick) => tick + 1)
            }}>Apply usage filters</button>
          </div>}
          <div className="relative">
            <Search size={16} className="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-slate-500" aria-hidden="true" />
            <input
              type="search"
              aria-label="Search caller API keys"
              placeholder="Search name, subject, or prefix"
              className="pl-9"
              value={query}
              onChange={(event) => setQuery(event.target.value)}
            />
          </div>
          <p className="muted mt-2 text-xs tabular-nums" aria-live="polite">
            {visible.length} of {callerKeys.length} key{callerKeys.length === 1 ? '' : 's'} shown
          </p>
          {client ? (
            <p className="muted mt-1 text-xs" data-testid="caller-key-stats-note">
              Usage columns are read-only telemetry rollups keyed by subject (24h / 7d); they never read or change the authoritative caller-keys configuration. Shared subjects aggregate multiple keys. Applied group: {group || 'all visible groups'}.
            </p>
          ) : null}
        </div>

        {visible.length ? (
          <table className="data-table" data-testid="caller-keys-table" aria-label="Caller API keys">
            <thead>
              <tr>
                <th scope="col">Key / Identity</th>
                <th scope="col">Scope</th>
                {client ? <th scope="col">Usage (read-only)</th> : null}
                <th scope="col" className="w-28">Status</th>
                <th scope="col" className="w-36 text-right"><span className="sr-only">Actions</span></th>
              </tr>
            </thead>
            <tbody>
              {visible.map((item) => {
                const id = `${item.meta.namespace}/${item.meta.name}`
                const expired = isExpired(item.spec.expiresAt)
                const toggling = togglingKey === id
                return (
                  <tr
                    key={id}
                    className="cursor-pointer hover:bg-slate-50"
                    data-testid={`caller-key-row-${item.meta.name}`}
                    onClick={canWrite ? () => setEditing(item) : undefined}
                  >
                    <td>
                      <button
                        type="button"
                        className="resource-link" disabled={!canWrite}
                        onClick={(ev) => { ev.stopPropagation(); setEditing(item) }}
                      >
                        {item.meta.name}
                      </button>
                      <p className="muted mt-1 text-xs wrap-anywhere">
                        <span>{item.meta.namespace}</span> · subject <code>{item.spec.subject}</code>
                        {item.spec.keyPrefix ? <> · <code>{item.spec.keyPrefix}</code></> : null}
                      </p>
                      {item.spec.description ? (
                        <p className="muted mt-0.5 text-xs wrap-anywhere">{item.spec.description}</p>
                      ) : null}
                    </td>
                    <td>
                      <p className="text-xs text-slate-700">
                        Entries:{' '}
                        {item.spec.allowedEntries?.length
                          ? item.spec.allowedEntries.map((entry) => <code key={entry} className="mr-1">{entry}</code>)
                          : <span className="muted">All enabled entries</span>}
                      </p>
                      <p className="mt-1 text-xs text-slate-700">
                        Models:{' '}
                        {item.spec.allowedModels !== undefined
                          ? item.spec.allowedModels.length > 0
                            ? item.spec.allowedModels.map((model) => <code key={model} className="mr-1">{model}</code>)
                            : <span className="text-rose-700">None (blocked)</span>
                          : <span className="muted">All models</span>}
                      </p>
                      {item.spec.expiresAt ? (
                        <p className="muted mt-1 text-xs">Expires {item.spec.expiresAt}</p>
                      ) : null}
                    </td>
                    {client ? (
                      <td className="text-xs" data-testid={`caller-key-stats-${item.meta.name}`}>
                        <StatsCells stats={stats?.get(item.meta.namespace)} subject={item.spec.subject} />
                      </td>
                    ) : null}
                    <td>
                      {!item.spec.enabled ? (
                        <span className="badge badge-neutral" data-testid={`caller-key-status-${item.meta.name}`}>Disabled</span>
                      ) : expired ? (
                        <span className="badge badge-pending" data-testid={`caller-key-status-${item.meta.name}`}>Expired</span>
                      ) : (
                        <span className="badge badge-ready" data-testid={`caller-key-status-${item.meta.name}`}>Active</span>
                      )}
                    </td>
                    <td className="text-right">
                      <div className="inline-flex items-center justify-end gap-0.5">
                        <button
                          type="button"
                          className="icon-btn hover:bg-amber-50 hover:text-amber-800"
                          aria-label={item.spec.enabled ? `Disable ${id}` : `Enable ${id}`}
                          title={item.spec.enabled ? 'Disable key immediately' : 'Enable key immediately'}
                          disabled={toggling || !canWrite}
                          data-testid={`toggle-caller-key-${item.meta.name}`}
                          onClick={(ev) => { ev.stopPropagation(); void toggleEnabled(item) }}
                        >
                          <Power size={15} aria-hidden="true" />
                        </button>
                        <button
                          type="button"
                          className="icon-btn hover:bg-indigo-50 hover:text-accent"
                          aria-label={`Edit ${id}`}
                          title={`Edit ${id}`}
                          disabled={!canWrite} data-testid={`edit-caller-key-${item.meta.name}`}
                          onClick={(ev) => { ev.stopPropagation(); setEditing(item) }}
                        >
                          <Pencil size={15} aria-hidden="true" />
                        </button>
                        <button
                          type="button"
                          className="icon-btn"
                          aria-label={`Delete ${id}`}
                          title={`Delete ${id}`}
                          disabled={!canDelete} data-testid={`delete-caller-key-${item.meta.name}`}
                          onClick={(ev) => { ev.stopPropagation(); setDeleteError(null); setDeleteTarget(item) }}
                        >
                          <Trash2 size={15} aria-hidden="true" />
                        </button>
                      </div>
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        ) : (
          <div className="empty-state border-t border-slate-200">
            <KeySquare size={22} className="text-slate-500" aria-hidden="true" />
            <p className="font-semibold">{callerKeys.length ? 'No matching API keys' : 'No caller API keys yet'}</p>
            <p className="muted max-w-md text-sm">
              {callerKeys.length
                ? 'Try another search term.'
                : 'Create one key here and reuse it across all API-key protected entries in this namespace. Keys hot-sync immediately without publishing.'}
            </p>
            {query ? (
              <button type="button" className="btn mt-2" onClick={() => setQuery('')}>Clear search</button>
            ) : (
              <button type="button" className="btn btn-primary mt-2" disabled={!canWrite} onClick={() => setEditing('new')}>
                <Plus size={16} aria-hidden="true" /> New API key
              </button>
            )}
          </div>
        )}
      </section>

      {editing !== null ? (
        <CallerKeyDialog
          existing={editing === 'new' ? undefined : editing}
          namespaces={namespaces}
          entriesByNamespace={entriesByNamespace}
          knownModels={knownModels}
          onClose={() => setEditing(null)}
          onSave={onSave}
        />
      ) : null}

      <DeleteConfirm
        open={Boolean(deleteTarget)}
        resourceName={deleteTarget ? `${deleteTarget.meta.namespace}/${deleteTarget.meta.name}` : ''}
        source={deleteTarget?.meta.source}
        busy={deleting}
        error={deleteError}
        onCancel={() => setDeleteTarget(null)}
        onConfirm={() => void confirmDelete()}
      />
    </div>
  )
}

function CallerKeyDialog({
  existing,
  namespaces,
  entriesByNamespace,
  knownModels,
  onClose,
  onSave,
}: {
  existing?: CallerKey
  namespaces: string[]
  entriesByNamespace: Record<string, string[]>
  knownModels: string[]
  onClose: () => void
  onSave: CallerKeysPanelProps['onSave']
}) {
  const dialog = useRef<HTMLDialogElement>(null)
  const isEdit = Boolean(existing)
  const [namespace, setNamespace] = useState(existing?.meta.namespace ?? (namespaces.includes('default') ? 'default' : namespaces[0] ?? 'default'))
  const [name, setName] = useState(existing?.meta.name ?? '')
  const [subject, setSubject] = useState(
    existing && existing.spec.subject !== existing.meta.name ? existing.spec.subject : '',
  )
  const [description, setDescription] = useState(existing?.spec.description ?? '')
  const [selectedEntries, setSelectedEntries] = useState<string[]>(existing?.spec.allowedEntries ?? [])
  const [modelsText, setModelsText] = useState(existing?.spec.allowedModels?.join(', ') ?? '')
  const [denyAllModels, setDenyAllModels] = useState(existing?.spec.allowedModels?.length === 0)
  const [expiresAt, setExpiresAt] = useState(existing?.spec.expiresAt ?? '')
  const [enabled, setEnabled] = useState(existing?.spec.enabled ?? true)
  const [customSecret, setCustomSecret] = useState('')
  const [rotate, setRotate] = useState(false)
  const [revision, setRevision] = useState(existing?.meta.revision)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [revealedSecret, setRevealedSecret] = useState<string | null>(null)
  const [copied, setCopied] = useState(false)
  const [savedBanner, setSavedBanner] = useState(false)

  useEffect(() => {
    const element = dialog.current
    if (!element) return
    const trigger = document.activeElement
    element.showModal()
    return () => {
      element.close()
      if (trigger instanceof HTMLElement && trigger.isConnected) trigger.focus()
    }
  }, [])

  const nsEntries = entriesByNamespace[namespace] ?? []

  function toggleEntry(entryName: string) {
    setSelectedEntries((prev) => (
      prev.includes(entryName) ? prev.filter((item) => item !== entryName) : [...prev, entryName]
    ))
  }

  function addModelSuggestion(model: string) {
    const current = parseCsv(modelsText)
    if (current.includes(model)) return
    setDenyAllModels(false)
    setModelsText([...current, model].join(', '))
  }

  async function copySecret() {
    if (!revealedSecret) return
    try {
      await navigator.clipboard?.writeText(revealedSecret)
      setCopied(true)
      setTimeout(() => setCopied(false), 1800)
    } catch {
      setCopied(false)
    }
  }

  async function handleSubmit(event: FormEvent) {
    event.preventDefault()
    if (busy) return
    const trimmedName = name.trim()
    const trimmedSubject = subject.trim() || trimmedName
    if (!trimmedName) {
      setError('Key name is required.')
      return
    }
    const models = parseCsv(modelsText)
    const write: CallerKeyWrite = {
      subject: trimmedSubject,
      description: revision ? description.trim() : description.trim() || undefined,
      allowedEntries: revision || selectedEntries.length > 0 ? selectedEntries : undefined,
      allowedModels: models.length > 0 ? models : denyAllModels ? [] : revision ? null : undefined,
      enabled,
      expiresAt: revision ? expiresAt.trim() : expiresAt.trim() || undefined,
      ...(customSecret.trim() ? { secret: customSecret.trim() } : {}),
      ...(rotate ? { rotate: true } : {}),
    }
    setBusy(true)
    setError(null)
    setSavedBanner(false)
    try {
      const res = await onSave(namespace, trimmedName, write, revision)
      setRevision(res.meta.revision)
      setCustomSecret('')
      setRotate(false)
      if (res.secret) {
        setRevealedSecret(res.secret)
      }
      setSavedBanner(true)
    } catch (err) {
      if (err instanceof AdminAPIError && err.status === 412) {
        setError(isEdit
          ? 'This key was modified concurrently. Close and reopen to reload the latest revision.'
          : 'A caller API key with that name already exists in this namespace.')
      } else {
        setError(err instanceof Error ? err.message : 'Failed to save caller API key.')
      }
    } finally {
      setBusy(false)
    }
  }

  return (
    <dialog
      ref={dialog}
      className="modal modal-wide"
      aria-labelledby="caller-key-dialog-title"
      data-testid="caller-key-dialog"
      onCancel={(event) => { event.preventDefault(); if (!busy) onClose() }}
      onClick={(event) => { if (event.target === event.currentTarget && !busy) onClose() }}
    >
      <div className="stack gap-4">
        <div className="flex items-start justify-between gap-3 border-b border-slate-200 pb-4">
          <div className="min-w-0">
            <h2 id="caller-key-dialog-title">{isEdit ? `Edit caller API key` : 'New caller API key'}</h2>
            <p className="muted mt-1 text-xs">
              Hot-synced to data planes immediately. No Publish required.
            </p>
          </div>
          <button
            type="button"
            className="icon-btn shrink-0 hover:bg-slate-100 hover:text-slate-900"
            aria-label="Close caller key dialog"
            onClick={onClose}
            disabled={busy}
            data-testid="close-caller-key-dialog"
          >
            <X size={18} aria-hidden="true" />
          </button>
        </div>

        {revealedSecret ? (
          <div className="ok space-y-2" role="status" data-testid="revealed-caller-key">
            <p className="font-semibold">Copy your new caller API key now — it will not be shown again.</p>
            <div className="flex flex-wrap items-center gap-2">
              <code className="flex-1 rounded bg-white/80 px-2.5 py-1.5 font-mono text-xs text-slate-950 select-all" data-testid="revealed-caller-key-value">
                {revealedSecret}
              </code>
              <button type="button" className="btn" onClick={() => void copySecret()}>
                {copied ? <><Check size={14} aria-hidden="true" /> Copied</> : <><Copy size={14} aria-hidden="true" /> Copy</>}
              </button>
            </div>
          </div>
        ) : savedBanner ? (
          <p className="ok" role="status" data-testid="caller-key-saved">Saved and synced to data planes.</p>
        ) : null}

        <form className="stack gap-4" onSubmit={handleSubmit} aria-busy={busy}>
          <fieldset className="grid-2" disabled={busy}>
            <label>
              Namespace
              <select value={namespace} disabled={isEdit || Boolean(revision)} onChange={(ev) => setNamespace(ev.target.value)}>
                {namespaces.map((ns) => <option key={ns} value={ns}>{ns}</option>)}
              </select>
            </label>
            <label>
              Key name
              <input
                required
                disabled={isEdit || Boolean(revision)}
                placeholder="team-chat-key"
                value={name}
                onChange={(ev) => setName(ev.target.value)}
                data-testid="field-ck-name"
              />
            </label>
            <label>
              Subject (optional)
              <input
                placeholder="Defaults to key name (group multiple keys under one caller)"
                value={subject}
                onChange={(ev) => setSubject(ev.target.value)}
                data-testid="field-ck-subject"
              />
            </label>
            <label>
              Description (optional)
              <input
                placeholder="Production app key"
                value={description}
                onChange={(ev) => setDescription(ev.target.value)}
                data-testid="field-ck-description"
              />
            </label>

            <div className="stack sm:col-span-2">
              <label>
                Allowed models (optional, comma-separated)
                <input
                  placeholder={denyAllModels ? 'No model access' : 'Leave empty to allow all routed models'}
                  value={modelsText}
                  onChange={(ev) => { setDenyAllModels(false); setModelsText(ev.target.value) }}
                  data-testid="field-ck-models"
                />
              </label>
              {denyAllModels ? (
                <button type="button" className="resource-link self-start" onClick={() => setDenyAllModels(false)}>
                  Allow all routed models
                </button>
              ) : null}
              {knownModels.length > 0 ? (
                <div className="flex flex-wrap items-center gap-1.5">
                  <span className="muted text-xs">Quick add:</span>
                  {knownModels.map((model) => (
                    <button
                      key={model}
                      type="button"
                      className="rounded-md border border-slate-200 bg-slate-50 px-2 py-0.5 text-xs text-slate-700 hover:bg-indigo-50 hover:text-accent"
                      onClick={() => addModelSuggestion(model)}
                    >
                      + {model}
                    </button>
                  ))}
                </div>
              ) : null}
            </div>

            {nsEntries.length > 0 ? (
              <fieldset className="choice-card sm:col-span-2">
                <legend>Allowed entries (optional)</legend>
                <p className="hint">Leave all unchecked to allow every API-key protected entry in <code>{namespace}</code>.</p>
                <div className="flex flex-wrap gap-4">
                  {nsEntries.map((entryName) => (
                    <label key={entryName} className="choice">
                      <input
                        type="checkbox"
                        checked={selectedEntries.includes(entryName)}
                        onChange={() => toggleEntry(entryName)}
                      />
                      <span><code>{entryName}</code></span>
                    </label>
                  ))}
                </div>
              </fieldset>
            ) : null}

            <label>
              Expires at (optional, RFC3339)
              <input
                placeholder="2027-01-01T00:00:00Z"
                value={expiresAt}
                onChange={(ev) => setExpiresAt(ev.target.value)}
                data-testid="field-ck-expires"
              />
            </label>

            {!isEdit && !revision ? (
              <label>
                Custom secret (optional)
                <input
                  type="password"
                  autoComplete="off"
                  spellCheck={false}
                  placeholder="Leave blank to auto-generate ib-key-…"
                  value={customSecret}
                  onChange={(ev) => setCustomSecret(ev.target.value)}
                  data-testid="field-ck-secret"
                />
              </label>
            ) : (
              <div className="stack justify-end pb-1">
                <label className="choice">
                  <input
                    type="checkbox"
                    checked={rotate}
                    onChange={(ev) => setRotate(ev.target.checked)}
                    data-testid="field-ck-rotate"
                  />
                  <span>
                    <RotateCcw size={13} className="mr-1 inline" aria-hidden="true" />
                    <strong>Rotate secret</strong> — issue a fresh key and invalidate the previous secret immediately
                  </span>
                </label>
              </div>
            )}

            <div className="sm:col-span-2">
              <label className="choice">
                <input
                  type="checkbox"
                  checked={enabled}
                  onChange={(ev) => setEnabled(ev.target.checked)}
                  data-testid="field-ck-enabled"
                />
                <span><strong>Enabled</strong> — uncheck to revoke access immediately</span>
              </label>
            </div>
          </fieldset>

          {error ? <p className="error" role="alert">{error}</p> : null}

          <div className="flex flex-wrap justify-end gap-2 border-t border-slate-200 pt-4">
            <button type="button" className="btn" onClick={onClose} disabled={busy}>
              {revealedSecret ? 'Done' : 'Close'}
            </button>
            <button type="submit" className="btn btn-primary" disabled={busy} data-testid="save-caller-key">
              {busy ? 'Saving…' : isEdit || revision ? 'Save changes' : 'Create API key'}
            </button>
          </div>
        </form>
      </div>
    </dialog>
  )
}

function bySubject(items?: TelemetryCallerKeyStat[]): StatsBySubject {
  const map: StatsBySubject = Object.create(null)
  for (const item of items ?? []) {
    if (item?.subject) map[item.subject] = item
  }
  return map
}

function StatsCells({ stats, subject }: {
  stats?: SubjectWindows
  subject: string
}) {
  if (!stats) return <>Checking access…</>
  if (stats.issue) return <>{stats.issue}</>
  const day = stats.day?.items?.[subject]
  const week = stats.week?.items?.[subject]
  const num = (value?: number) => typeof value === 'number' && Number.isFinite(value) ? value.toLocaleString() : '-'
  const lastSeen = [week?.lastSeenAt, day?.lastSeenAt].find((value) => Boolean(value))
  let formatted = '-'
  if (lastSeen) {
    const parsed = Date.parse(lastSeen)
    formatted = Number.isFinite(parsed) ? new Date(parsed).toLocaleString() : lastSeen
  }
  return (
    <div className="stack gap-0.5 tabular-nums">
      {(['day', 'week'] as const).map((key) => {
        const item = stats[key]?.items?.[subject]
        return <p key={key}>{key === 'day' ? '24h' : '7d'}: {!stats[key] ? 'Loading…' :
          stats[key].issue ?? (item ? <><strong>{num(item.requests)}</strong> req · <strong>{num(item.totalTokens)}</strong> tokens</> : 'No subject records returned.')}</p>
      })}
      {stats.note && <p className="muted">{stats.note}</p>}
      <p className="muted">Last active: {formatted}</p>
    </div>
  )
}

function parseCsv(text: string): string[] {
  return text.split(',').map((item) => item.trim()).filter(Boolean)
}

function isExpired(expiresAt?: string): boolean {
  if (!expiresAt) return false
  const ms = Date.parse(expiresAt)
  return Number.isFinite(ms) && ms <= Date.now()
}


function useSubjectStats(client: AdminClient | undefined, callerKeys: CallerKey[] | undefined,
  namespace: string, group: string, statsTick: number) {
  const [result, setResult] = useState<{
    client: AdminClient
    callerKeys?: CallerKey[]
    tick: number
    data: Map<string, SubjectWindows>
  }>()
  const stats = result && result.client === client && result.callerKeys === callerKeys && result.tick === statsTick
    ? result.data : undefined

  useEffect(() => {
    if (!client || callerKeys?.length === 0) return
    let cancelled = false
    const data = new Map<string, SubjectWindows>()
    function update(ns: string, value: SubjectWindows) {
      if (cancelled || !client || data.get(ns)?.issue === denied) return
      data.set(ns, value)
      setResult({ client, callerKeys, tick: statsTick, data: new Map(data) })
    }
    void (async () => {
      const scopes = new Set(callerKeys ? callerKeys.map((key) => key.meta.namespace).filter((ns) => !namespace || namespace === ns) : [namespace])
      try {
        const access = await client.getCapabilities()
        for (const ns of scopes) {
          if (cancelled) return
          const scope = { namespace: ns, ...(group ? { releaseGroup: group } : {}) }
          const { issue, note } = telemetryState(access, 'telemetry.callerKeyStats', scope, ['window'])
          if (issue) {
            update(ns, { issue })
            continue
          }
          await Promise.all((['day', 'week'] as const).map(async (key) => {
            const window = key === 'day' ? '24h' : '7d'
            try {
              const response = await client.getTelemetryCallerKeyStats({ ...scope, window })
              if (!current(access)) { update(ns, { issue: expired }); return }
              update(ns, { ...data.get(ns), note, [key]: { items: bySubject(response.items) } })
            } catch (error) {
              const message = queryFailure(error)
              update(ns, message === denied ? { issue: denied } : { ...data.get(ns), [key]: { issue: message } })
            }
          }))
        }
      } catch (error) {
        for (const ns of scopes) update(ns, { issue: queryFailure(error) })
      }
    })()
    return () => { cancelled = true }
  }, [client, callerKeys, statsTick, namespace, group])
  return stats
}

// A stats-only grant must work without listing credentials or fetching a snapshot.
export function SubjectUsage({ client, namespace, releaseGroup }: {
  client: AdminClient; namespace: string; releaseGroup: string
}) {
  const [scope, setScope] = useState({ namespace, releaseGroup, tick: 0 })
  const stats = useSubjectStats(client, undefined, scope.namespace, scope.releaseGroup, scope.tick)?.get(scope.namespace)
  const subjects = new Set([...Object.keys(stats?.day?.items ?? {}), ...Object.keys(stats?.week?.items ?? {})])
  return (
    <section className="panel panel-body stack gap-4">
      <h2>Caller subject usage</h2>
      <p className="muted">Shared subjects are aggregated across keys. These are not individual key counts.</p>
      <form className="flex flex-wrap items-end gap-3" onSubmit={(event) => {
        event.preventDefault()
        const fields = new FormData(event.currentTarget)
        setScope({ namespace: String(fields.get('namespace')).trim(),
          releaseGroup: String(fields.get('group')).trim(), tick: scope.tick + 1 })
      }}>
        <label>Namespace<input name="namespace" className="input" defaultValue={namespace} /></label>
        <label>Release group<input name="group" className="input" defaultValue={releaseGroup} /></label>
        <button className="btn">Apply usage filters</button>
      </form>
      <p className="muted">{scope.namespace || 'All namespaces'} · {scope.releaseGroup || 'All groups'}</p>
      {subjects.size ? Array.from(subjects, (subject) => (
        <div key={subject}><strong>{subject}</strong><StatsCells stats={stats} subject={subject} /></div>
      )) : <StatsCells stats={stats} subject="" />}
    </section>
  )
}
