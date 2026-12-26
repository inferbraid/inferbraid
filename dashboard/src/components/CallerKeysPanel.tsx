import { issueText } from '../i18n/observationIssues'
import { useI18n } from '../i18n'
import { callerKeysCopy } from '../i18n/callerKeys'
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
  const { locale } = useI18n()
  const copy = callerKeysCopy[locale]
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
      setToggleError(err instanceof Error ? err.message : copy.failedToUpdateKeyState)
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
      setDeleteError(err instanceof Error ? err.message : copy.deleteFailed)
    } finally {
      setDeleting(false)
    }
  }

  return (
    <div className="stack gap-5" data-testid="caller-keys-panel">
      <section className="panel panel-body" data-testid="guide-caller-keys">
        <p>
          {copy.callerApiKeysAuthenticateInboundInference} <strong>{copy.takesEffectImmediately}</strong> {copy.noPublishRequiredThisIsSeparate} <em>{copy.upstreamCredentials}</em> {copy.whichTheGatewaySendsToModel}
        </p>
      </section>

      {toggleError ? <p className="error" role="alert">{toggleError}</p> : null}

      <section className="panel min-w-0 overflow-hidden" aria-labelledby="caller-keys-title" aria-busy={refreshing}>
        <div className="p-4 sm:p-5">
          <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
            <h2 id="caller-keys-title">{copy.callerApiKeys}</h2>
            <div className="flex flex-wrap gap-2">
              <button type="button" className="btn" disabled={refreshing} onClick={() => { onRefresh(); setStatsTick((value) => value + 1) }}>
                <RefreshCw size={15} className={refreshing ? 'motion-safe:animate-spin' : undefined} aria-hidden="true" />
                {refreshing ? copy.refreshing : copy.refresh}
              </button>
              <button
                type="button"
                className="btn btn-primary"
                disabled={!canWrite}
                data-testid="new-caller-key"
                onClick={() => setEditing('new')}
              >
                <Plus size={16} aria-hidden="true" /> {copy.newApiKey}
              </button>
            </div>
          </div>
          {client && <div className="flex flex-wrap items-end gap-3 mb-3">
            <label>{copy.namespace}<select value={namespace} className="input" data-testid="stats-namespace"
              onChange={(event) => { setNamespace(event.target.value); setStatsTick((tick) => tick + 1) }}>
              <option value="">{copy.allVisibleNamespaces}</option>
              {namespaces.map((ns) => <option key={ns}>{ns}</option>)}
            </select></label>
            <label>{copy.usageReleaseGroup}<input className="input" data-testid="stats-group" value={groupDraft}
              placeholder={copy.allGroups} onChange={(event) => setGroupDraft(event.target.value)} /></label>
            <button className="btn" data-testid="stats-apply" onClick={() => {
              setGroup(groupDraft.trim())
              setStatsTick((tick) => tick + 1)
            }}>{copy.applyUsageFilters}</button>
          </div>}
          <div className="relative">
            <Search size={16} className="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-slate-500" aria-hidden="true" />
            <input
              type="search"
              aria-label={copy.searchCallerApiKeys}
              placeholder={copy.searchNameSubjectOrPrefix}
              className="pl-9"
              value={query}
              onChange={(event) => setQuery(event.target.value)}
            />
          </div>
          <p className="muted mt-2 text-xs tabular-nums" aria-live="polite">
            {visible.length} {copy.of} {callerKeys.length} {copy.key}{locale === 'zh-CN' || callerKeys.length === 1 ? '' : 's'} {copy.shown}
          </p>
          {client ? (
            <p className="muted mt-1 text-xs" data-testid="caller-key-stats-note">
              {copy.usageColumnsAreReadOnlyTelemetry} {group || copy.allVisibleGroups}.
            </p>
          ) : null}
        </div>

        {visible.length ? (
          <div className="overflow-x-auto">
          <table className="data-table" data-testid="caller-keys-table" aria-label={copy.callerApiKeys}>
            <thead>
              <tr>
                <th scope="col">{copy.keyIdentity}</th>
                <th scope="col">{copy.scope}</th>
                {client ? <th scope="col">{copy.usageReadOnly}</th> : null}
                <th scope="col" className="w-28">{copy.status}</th>
                <th scope="col" className="w-36 text-right"><span className="sr-only">{copy.actions}</span></th>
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
                    className="cursor-pointer hover:bg-slate-50 [[data-theme=dark]_&]:hover:bg-slate-800"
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
                        <span>{item.meta.namespace}</span> {copy.subject} <code>{item.spec.subject}</code>
                        {item.spec.keyPrefix ? <> · <code>{item.spec.keyPrefix}</code></> : null}
                      </p>
                      {item.spec.description ? (
                        <p className="muted mt-0.5 text-xs wrap-anywhere">{item.spec.description}</p>
                      ) : null}
                    </td>
                    <td>
                      <p className="text-xs text-slate-700 [[data-theme=dark]_&]:text-slate-300">
                        {copy.entries}{' '}
                        {item.spec.allowedEntries?.length
                          ? item.spec.allowedEntries.map((entry) => <code key={entry} className="mr-1">{entry}</code>)
                          : <span className="muted">{copy.allEnabledEntries}</span>}
                      </p>
                      <p className="mt-1 text-xs text-slate-700 [[data-theme=dark]_&]:text-slate-300">
                        {copy.models}{' '}
                        {item.spec.allowedModels !== undefined
                          ? item.spec.allowedModels.length > 0
                            ? item.spec.allowedModels.map((model) => <code key={model} className="mr-1">{model}</code>)
                            : <span className="text-rose-700">{copy.noneBlocked}</span>
                          : <span className="muted">{copy.allModels}</span>}
                      </p>
                      {item.spec.expiresAt ? (
                        <p className="muted mt-1 text-xs">{copy.expires} {item.spec.expiresAt}</p>
                      ) : null}
                    </td>
                    {client ? (
                      <td className="text-xs" data-testid={`caller-key-stats-${item.meta.name}`}>
                        <StatsCells stats={stats?.get(item.meta.namespace)} subject={item.spec.subject} />
                      </td>
                    ) : null}
                    <td>
                      {!item.spec.enabled ? (
                        <span className="badge badge-neutral" data-testid={`caller-key-status-${item.meta.name}`}>{copy.disabled}</span>
                      ) : expired ? (
                        <span className="badge badge-pending" data-testid={`caller-key-status-${item.meta.name}`}>{copy.expired}</span>
                      ) : (
                        <span className="badge badge-ready" data-testid={`caller-key-status-${item.meta.name}`}>{copy.active}</span>
                      )}
                    </td>
                    <td className="text-right">
                      <div className="inline-flex items-center justify-end gap-0.5">
                        <button
                          type="button"
                          className="icon-btn hover:bg-amber-50 hover:text-amber-800"
                          aria-label={item.spec.enabled ? `${copy.disable} ${id}` : `${copy.enable} ${id}`}
                          title={item.spec.enabled ? copy.disableKeyImmediately : copy.enableKeyImmediately}
                          disabled={toggling || !canWrite}
                          data-testid={`toggle-caller-key-${item.meta.name}`}
                          onClick={(ev) => { ev.stopPropagation(); void toggleEnabled(item) }}
                        >
                          <Power size={15} aria-hidden="true" />
                        </button>
                        <button
                          type="button"
                          className="icon-btn hover:bg-indigo-50 hover:text-accent"
                          aria-label={`${copy.edit} ${id}`}
                          title={`${copy.edit} ${id}`}
                          disabled={!canWrite} data-testid={`edit-caller-key-${item.meta.name}`}
                          onClick={(ev) => { ev.stopPropagation(); setEditing(item) }}
                        >
                          <Pencil size={15} aria-hidden="true" />
                        </button>
                        <button
                          type="button"
                          className="icon-btn"
                          aria-label={`${copy.delete} ${id}`}
                          title={`${copy.delete} ${id}`}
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
          </div>
        ) : (
          <div className="empty-state border-t border-slate-200">
            <KeySquare size={22} className="text-slate-500" aria-hidden="true" />
            <p className="font-semibold">{callerKeys.length ? copy.noMatchingApiKeys : copy.noCallerApiKeysYet}</p>
            <p className="muted max-w-md text-sm">
              {callerKeys.length
                ? copy.tryAnotherSearchTerm
                : copy.createOneKeyHereAndReuse}
            </p>
            {query ? (
              <button type="button" className="btn mt-2" onClick={() => setQuery('')}>{copy.clearSearch}</button>
            ) : (
              <button type="button" className="btn btn-primary mt-2" disabled={!canWrite} onClick={() => setEditing('new')}>
                <Plus size={16} aria-hidden="true" /> {copy.newApiKey}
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
  const copy = callerKeysCopy[useI18n().locale]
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
      setError(copy.keyNameIsRequired)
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
          ? copy.thisKeyWasModifiedConcurrentlyClose
          : copy.aCallerApiKeyWithThat)
      } else {
        setError(err instanceof Error ? err.message : copy.failedToSaveCallerApiKey)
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
            <h2 id="caller-key-dialog-title">{isEdit ? copy.editKey : copy.newCallerApiKey}</h2>
            <p className="muted mt-1 text-xs">
              {copy.hotSyncedToDataPlanesImmediately}
            </p>
          </div>
          <button
            type="button"
            className="icon-btn shrink-0 hover:bg-slate-100 hover:text-slate-900"
            aria-label={copy.closeCallerKeyDialog}
            onClick={onClose}
            disabled={busy}
            data-testid="close-caller-key-dialog"
          >
            <X size={18} aria-hidden="true" />
          </button>
        </div>

        {revealedSecret ? (
          <div className="ok space-y-2" role="status" data-testid="revealed-caller-key">
            <p className="font-semibold">{copy.copyYourNewCallerApiKey}</p>
            <div className="flex flex-wrap items-center gap-2">
              <code className="min-w-0 flex-1 break-all rounded bg-white/80 px-2.5 py-1.5 font-mono text-xs text-slate-950 select-all" data-testid="revealed-caller-key-value">
                {revealedSecret}
              </code>
              <button type="button" className="btn" onClick={() => void copySecret()}>
                {copied ? <><Check size={14} aria-hidden="true" /> {copy.copied}</> : <><Copy size={14} aria-hidden="true" /> {copy.copy}</>}
              </button>
            </div>
          </div>
        ) : savedBanner ? (
          <p className="ok" role="status" data-testid="caller-key-saved">{copy.savedAndSyncedToDataPlanes}</p>
        ) : null}

        <form className="stack gap-4" onSubmit={handleSubmit} aria-busy={busy}>
          <fieldset className="grid-2" disabled={busy}>
            <label>
              {copy.namespace}
              <select value={namespace} disabled={isEdit || Boolean(revision)} onChange={(ev) => setNamespace(ev.target.value)}>
                {namespaces.map((ns) => <option key={ns} value={ns}>{ns}</option>)}
              </select>
            </label>
            <label>
              {copy.keyName}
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
              {copy.subjectOptional}
              <input
                placeholder={copy.defaultsToKeyNameGroupMultiple}
                value={subject}
                onChange={(ev) => setSubject(ev.target.value)}
                data-testid="field-ck-subject"
              />
            </label>
            <label>
              {copy.descriptionOptional}
              <input
                placeholder={copy.productionAppKey}
                value={description}
                onChange={(ev) => setDescription(ev.target.value)}
                data-testid="field-ck-description"
              />
            </label>

            <div className="stack sm:col-span-2">
              <label>
                {copy.allowedModelsOptionalCommaSeparated}
                <input
                  placeholder={denyAllModels ? copy.noModelAccess : copy.leaveEmptyToAllowAllRouted}
                  value={modelsText}
                  onChange={(ev) => { setDenyAllModels(false); setModelsText(ev.target.value) }}
                  data-testid="field-ck-models"
                />
              </label>
              {denyAllModels ? (
                <button type="button" className="resource-link self-start" onClick={() => setDenyAllModels(false)}>
                  {copy.allowAllRoutedModels}
                </button>
              ) : null}
              {knownModels.length > 0 ? (
                <div className="flex flex-wrap items-center gap-1.5">
                  <span className="muted text-xs">{copy.quickAdd}</span>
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
                <legend>{copy.allowedEntriesOptional}</legend>
                <p className="hint">{copy.leaveAllUncheckedToAllowEvery} <code>{namespace}</code>.</p>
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
              {copy.expiresAtOptionalRfc3339}
              <input
                placeholder="2027-01-01T00:00:00Z"
                value={expiresAt}
                onChange={(ev) => setExpiresAt(ev.target.value)}
                data-testid="field-ck-expires"
              />
            </label>

            {!isEdit && !revision ? (
              <label>
                {copy.customSecretOptional}
                <input
                  type="password"
                  autoComplete="off"
                  spellCheck={false}
                  placeholder={copy.leaveBlankToAutoGenerateIb}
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
                    <strong>{copy.rotateSecret}</strong> {copy.issueAFreshKeyAndInvalidate}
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
                <span><strong>{copy.enabled}</strong> {copy.uncheckToRevokeAccessImmediately}</span>
              </label>
            </div>
          </fieldset>

          {error ? <p className="error" role="alert">{error}</p> : null}

          <div className="flex flex-wrap justify-end gap-2 border-t border-slate-200 pt-4">
            <button type="button" className="btn" onClick={onClose} disabled={busy}>
              {revealedSecret ? copy.done : copy.close}
            </button>
            <button type="submit" className="btn btn-primary" disabled={busy} data-testid="save-caller-key">
              {busy ? copy.saving : isEdit || revision ? copy.saveChanges : copy.createApiKey}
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
  const { locale } = useI18n()
  const copy = callerKeysCopy[locale]
  if (!stats) return <>{copy.checkingAccess}</>
  if (stats.issue) return <>{issueText(stats.issue, locale)}</>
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
        return <p key={key}>{key === 'day' ? '24h' : '7d'}: {!stats[key] ? copy.loading :
          stats[key].issue ? issueText(stats[key].issue, locale) : (item ? <><strong>{num(item.requests)}</strong> {copy.req} <strong>{num(item.totalTokens)}</strong> tokens</> : copy.noSubjectRecordsReturned)}</p>
      })}
      {stats.note && <p className="muted">{stats.note}</p>}
      <p className="muted">{copy.lastActive} {formatted}</p>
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
  const { locale } = useI18n()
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
          const { issue, note } = telemetryState(access, 'telemetry.callerKeyStats', scope, ['window'], locale)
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
  }, [client, callerKeys, statsTick, namespace, group, locale])
  return stats
}

// A stats-only grant must work without listing credentials or fetching a snapshot.
export function SubjectUsage({ client, namespace, releaseGroup }: {
  client: AdminClient; namespace: string; releaseGroup: string
}) {
  const copy = callerKeysCopy[useI18n().locale]
  const [scope, setScope] = useState({ namespace, releaseGroup, tick: 0 })
  const stats = useSubjectStats(client, undefined, scope.namespace, scope.releaseGroup, scope.tick)?.get(scope.namespace)
  const subjects = new Set([...Object.keys(stats?.day?.items ?? {}), ...Object.keys(stats?.week?.items ?? {})])
  return (
    <section className="panel panel-body stack gap-4">
      <h2>{copy.callerSubjectUsage}</h2>
      <p className="muted">{copy.sharedSubjectsAreAggregatedAcrossKeys}</p>
      <form className="flex flex-wrap items-end gap-3" onSubmit={(event) => {
        event.preventDefault()
        const fields = new FormData(event.currentTarget)
        setScope({ namespace: String(fields.get('namespace')).trim(),
          releaseGroup: String(fields.get('group')).trim(), tick: scope.tick + 1 })
      }}>
        <label>{copy.namespace}<input name="namespace" className="input" defaultValue={namespace} /></label>
        <label>{copy.releaseGroup}<input name="group" className="input" defaultValue={releaseGroup} /></label>
        <button className="btn">{copy.applyUsageFilters}</button>
      </form>
      <p className="muted">{scope.namespace || copy.allNamespaces} · {scope.releaseGroup || copy.allGroups}</p>
      {subjects.size ? Array.from(subjects, (subject) => (
        <div key={subject}><strong>{subject}</strong><StatsCells stats={stats} subject={subject} /></div>
      )) : <StatsCells stats={stats} subject="" />}
    </section>
  )
}
