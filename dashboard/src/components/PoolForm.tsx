import { useState, type FormEvent } from 'react'
import type { BackendPool, BackendPoolSpec, StagePipeline } from '../api/types'
import { l2Presets, withCurrent } from '../lib/catalog'
import { newEndpointID } from '../lib/createResource'
import { retainDraftOnConflict, type ConflictState } from '../lib/conflicts'
import { validateBackendPoolSpec } from '../lib/validation'
import { L2StageEditor } from './L2StageEditor'
import { SourceBadge } from './SourceBadge'
import { NameSelect } from './NameSelect'

export interface PoolFormProps {
  pool: BackendPool
  credentials?: string[]
  onSave: (spec: BackendPoolSpec, ifMatch: string) => Promise<BackendPool>
  disabled?: boolean
}

export function PoolForm({ pool, credentials = [], onSave, disabled }: PoolFormProps) {
  const [draft, setDraft] = useState<BackendPoolSpec>({ ...pool.spec })
  const [revision, setRevision] = useState(pool.meta.revision)
  const [conflict, setConflict] = useState<ConflictState<BackendPoolSpec> | null>(null)
  const [busy, setBusy] = useState(false)
  const [formError, setFormError] = useState<string | null>(null)
  const [saved, setSaved] = useState(false)
  const endpoints = draft.staticEndpoints ?? []
  const readOnlySource = pool.meta.source?.kind === 'crd'
  const credentialOptions = withCurrent(credentials, [draft.credentialRef])

  function updateEndpointAddress(index: number, address: string) {
    const next = [...(draft.staticEndpoints ?? [])]
    if (next[index]) next[index] = { ...next[index], address }
    else next.push({ id: newEndpointID(next), generation: '1', address, selectable: true })
    setDraft((prev) => ({ ...prev, staticEndpoints: next }))
    setSaved(false)
  }

  function addEndpoint() {
    const next = [...(draft.staticEndpoints ?? [])]
    next.push({ id: newEndpointID(next), generation: '1', address: '', selectable: true })
    setDraft((prev) => ({ ...prev, staticEndpoints: next }))
    setSaved(false)
  }

  function removeEndpoint(index: number) {
    const next = (draft.staticEndpoints ?? []).filter((_, item) => item !== index)
    setDraft((prev) => ({ ...prev, staticEndpoints: next }))
    setSaved(false)
  }

  async function handleSubmit(e: FormEvent) {
    e.preventDefault()
    if (readOnlySource) return
    const staticEndpoints = (draft.staticEndpoints ?? [])
      .map((endpoint) => ({ ...endpoint, address: endpoint.address.trim() }))
      .filter((endpoint) => endpoint.address)
    if (staticEndpoints.length === 0) {
      setFormError('At least one endpoint URL is required')
      return
    }
    const next = { ...draft, staticEndpoints }
    const invalid = validateBackendPoolSpec(next)[0]
    if (invalid) {
      setFormError(`${invalid.field}: ${invalid.message}`)
      return
    }
    setBusy(true)
    setFormError(null)
    try {
      const savedPool = await onSave(next, revision)
      setRevision(savedPool.meta.revision)
      setDraft({ ...savedPool.spec })
      setConflict(null)
      setSaved(true)
    } catch (err) {
      const kept = retainDraftOnConflict(draft, err, revision)
      if (kept) {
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
    <form className="stack" onSubmit={handleSubmit} aria-busy={busy} data-testid="pool-form">
      <div className="mb-1">
        <div className="flex flex-wrap items-center gap-2">
          <h3 className="wrap-anywhere">{pool.meta.name}</h3>
          <SourceBadge source={pool.meta.source} />
        </div>
        <p className="muted mt-1 text-xs">
          Backend pool · {pool.meta.namespace} · <code data-testid="pool-revision">{revision}</code>
        </p>
      </div>
      {readOnlySource ? (
        <p className="warn">
          This pool is managed by Kubernetes. Edit the CRD source for lasting changes; Admin edits may be overwritten on reconcile.
        </p>
      ) : null}
      <label>
        Pool type
        <select
          value={draft.kind}
          disabled={disabled || busy || readOnlySource}
          onChange={(ev) => {
            const nextKind = ev.target.value
            setDraft((prev) => ({
              ...prev,
              kind: nextKind,
              l2Pipeline: nextKind === 'external'
                ? {}
                : hasAnyL2Stage(prev.l2Pipeline)
                  ? prev.l2Pipeline
                  : JSON.parse(JSON.stringify(l2Presets[0].pipeline)) as StagePipeline,
            }))
            setSaved(false)
          }}
          data-testid="field-pool-kind"
        >
          {withCurrent(['self_hosted', 'external'], [draft.kind]).map((kind) => (
            <option value={kind} key={kind}>
              {kind === 'self_hosted' ? 'Self-hosted' : kind === 'external' ? 'External API' : kind}
            </option>
          ))}
        </select>
      </label>
      {draft.kind === 'external' ? (
        <p className="muted text-xs">
          External API pools skip L2 entirely. Protocol <code>{draft.protocol?.active || 'openai-chat@builtin'}</code>.
        </p>
      ) : (
        <L2StageEditor
          pipeline={draft.l2Pipeline ?? {}}
          disabled={disabled || busy || readOnlySource}
          onChange={(l2Pipeline) => {
            setDraft((prev) => ({ ...prev, l2Pipeline }))
            setSaved(false)
          }}
        />
      )}
      <p className="muted text-xs">
        Protocol <code>{draft.protocol?.active || 'openai-chat@builtin'}</code> (fixed in this console; change via Admin API if needed).
      </p>
      <label>
        Upstream model
        <input
          value={draft.upstreamModel ?? ''}
          disabled={disabled || busy || readOnlySource}
          onChange={(ev) => {
            setDraft((prev) => ({ ...prev, upstreamModel: ev.target.value || undefined }))
            setSaved(false)
          }}
        />
      </label>
      <NameSelect
        label="Credential name"
        values={credentialOptions}
        value={draft.credentialRef ?? ''}
        allowEmpty
        emptyLabel="No upstream authentication"
        disabled={disabled || busy || readOnlySource}
        testId="field-pool-credential"
        hint={credentials.length === 0 ? 'No credentials in this namespace. Create one before selecting it.' : 'Same namespace only.'}
        onChange={(credentialRef) => {
          setDraft((prev) => ({
            ...prev,
            credentialRef: credentialRef || undefined,
            upstreamAuth: credentialRef ? 'credential' : 'none',
          }))
          setSaved(false)
        }}
      />
      <div className="stack">
        <p className="font-medium">Endpoints</p>
        <p className="muted text-xs">Self-hosted pools use every selectable endpoint for in-pool routing. External pools use the list as upstream bases.</p>
        {(endpoints.length ? endpoints : [{ id: 'primary', generation: '1', address: '', selectable: true }]).map((endpoint, index) => (
          <div className="flex items-end gap-2" key={`${endpoint.id}-${index}`}>
            <label className="min-w-0 flex-1">
              {index === 0 ? 'Endpoint URL' : `Endpoint ${index + 1}`}
              <input
                value={endpoint.address}
                disabled={disabled || busy || readOnlySource}
                placeholder="https://models.example.test"
                onChange={(ev) => updateEndpointAddress(index, ev.target.value)}
                data-testid={index === 0 ? 'field-pool-endpoint' : `field-pool-endpoint-${index}`}
              />
            </label>
            {endpoints.length > 1 ? (
              <button type="button" className="btn" disabled={disabled || busy || readOnlySource} onClick={() => removeEndpoint(index)}>
                Remove
              </button>
            ) : null}
          </div>
        ))}
        <button type="button" className="btn" disabled={disabled || busy || readOnlySource} onClick={addEndpoint}>
          Add endpoint
        </button>
      </div>
      {conflict ? (
        <p className="warn" role="alert" data-testid="conflict-banner">
          Version conflict ({conflict.code}). Your input was kept; refresh intentionally if you want the
          server copy. Server revision hint: {conflict.serverRevision ?? 'unknown'}.
        </p>
      ) : null}
      {formError && !conflict ? <p className="error" role="alert">{formError}</p> : null}
      {saved ? <p className="ok" role="status">Draft saved. Publish a release to apply the change.</p> : null}
      <div className="border-t border-slate-200 pt-3">
        <button type="submit" className="btn btn-primary" disabled={disabled || busy || readOnlySource}>
          {busy ? 'Saving…' : 'Save draft'}
        </button>
      </div>
    </form>
  )
}

function hasAnyL2Stage(pipeline?: StagePipeline): boolean {
  if (!pipeline) return false
  return Boolean(
    pipeline.filter?.length ||
    pipeline.score?.length ||
    pipeline.pick?.length ||
    pipeline.postSchedule?.length,
  )
}
