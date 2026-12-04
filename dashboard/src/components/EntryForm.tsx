import { useState, type FormEvent } from 'react'
import type { Entry, EntrySpec } from '../api/types'
import { retainDraftOnConflict, type ConflictState } from '../lib/conflicts'
import { validateEntrySpec, type FieldError } from '../lib/validation'
import { SourceBadge } from './SourceBadge'

export interface EntryFormProps {
  entry: Entry
  onSave: (spec: EntrySpec, ifMatch: string) => Promise<Entry>
  disabled?: boolean
}

export function EntryForm({ entry, onSave, disabled }: EntryFormProps) {
  const [draft, setDraft] = useState<EntrySpec>({ ...entry.spec })
  const [revision, setRevision] = useState(entry.meta.revision)
  const [errors, setErrors] = useState<FieldError[]>([])
  const [conflict, setConflict] = useState<ConflictState<EntrySpec> | null>(null)
  const [busy, setBusy] = useState(false)
  const [formError, setFormError] = useState<string | null>(null)
  const [saved, setSaved] = useState(false)

  function update<K extends keyof EntrySpec>(key: K, value: EntrySpec[K]) {
    setDraft((prev) => ({ ...prev, [key]: value }))
    setSaved(false)
  }

  async function handleSubmit(e: FormEvent) {
    e.preventDefault()
    const fieldErrors = validateEntrySpec(draft)
    setErrors(fieldErrors)
    if (fieldErrors.length) return
    setBusy(true)
    setFormError(null)
    try {
      const saved = await onSave(draft, revision)
      setRevision(saved.meta.revision)
      setDraft({ ...saved.spec })
      setConflict(null)
      setSaved(true)
    } catch (err) {
      const kept = retainDraftOnConflict(draft, err, revision)
      if (kept) {
        // Keep user input; do not overwrite from server.
        setConflict(kept)
        setFormError(kept.message)
      } else {
        setFormError(err instanceof Error ? err.message : 'save failed')
      }
    } finally {
      setBusy(false)
    }
  }

  return (
    <form className="stack" onSubmit={handleSubmit} aria-busy={busy} data-testid="entry-form">
      <div className="mb-1">
        <div className="flex flex-wrap items-center gap-2">
          <h3 className="wrap-anywhere">{entry.meta.name}</h3>
          <SourceBadge source={entry.meta.source} />
        </div>
        <p className="muted mt-1 text-xs">
          Entry · {entry.meta.namespace} · <code data-testid="entry-revision">{revision}</code>
        </p>
      </div>
      <label>
        Release group
        <input
          value={draft.releaseGroup}
          disabled={disabled || busy}
          onChange={(ev) => update('releaseGroup', ev.target.value)}
          data-testid="field-releaseGroup"
        />
      </label>
      <label>
        Listener
        <input
          value={draft.listener}
          disabled={disabled || busy}
          onChange={(ev) => update('listener', ev.target.value)}
          data-testid="field-listener"
        />
      </label>
      <label>
        Host
        <input
          value={draft.host}
          disabled={disabled || busy}
          onChange={(ev) => update('host', ev.target.value)}
          data-testid="field-host"
        />
      </label>
      <label>
        Path prefix
        <input
          value={draft.pathPrefix}
          disabled={disabled || busy}
          onChange={(ev) => update('pathPrefix', ev.target.value)}
          data-testid="field-pathPrefix"
        />
      </label>
      <label>
        Match mode
        <input
          value={draft.matchMode}
          disabled={disabled || busy}
          onChange={(ev) => update('matchMode', ev.target.value)}
          data-testid="field-matchMode"
        />
      </label>
      <label>
        Protocol active
        <input
          value={draft.protocol.active}
          disabled={disabled || busy}
          onChange={(ev) => update('protocol', { ...draft.protocol, active: ev.target.value })}
          data-testid="field-protocol-active"
        />
      </label>
      {errors.map((err) => (
        <p key={err.field} className="error" role="alert" data-testid="validation-error">
          {err.field}: {err.message}
        </p>
      ))}
      {conflict ? (
        <p className="warn" role="alert" data-testid="conflict-banner">
          Version conflict ({conflict.code}). Your input was kept; refresh intentionally if you want the
          server copy. Server revision hint: {conflict.serverRevision ?? 'unknown'}.
        </p>
      ) : null}
      {formError && !conflict ? (
        <p className="error" role="alert">
          {formError}
        </p>
      ) : null}
      {saved ? <p className="ok" role="status">Draft saved. Publish a release to apply the change.</p> : null}
      <div className="border-t border-slate-200 pt-3">
        <button type="submit" className="btn btn-primary" disabled={disabled || busy}>
          {busy ? 'Saving…' : 'Save draft'}
        </button>
      </div>
    </form>
  )
}
