import { useFormCopy } from '../formCopy'
import { useState, type FormEvent } from 'react'
import { AdminAPIError, type AdminClient } from '../../api/client'
import type { ListedResource } from '../../api/types'
import { isSegment } from '../../lib/createResource'
import type { WorkspaceView } from '../SideNav'
import { EditorDialog } from '../EditorDialog'
import { useRouteReview, type ModelSyncDraft } from './RouteReview'

export type { ModelSyncDraft } from './RouteReview'

export interface ModelSyncDialogProps {
  namespace: string
  poolName: string
  poolRevision?: string
  upstreamModel?: string
  models: string[]
  /** Entry names in the same namespace. */
  entries: string[]
  /** Inventory rows used to detect existing routes (summary carries entry=…). */
  routes?: ListedResource[]
  client?: AdminClient
  /** Override the batch writer; defaults to AdminClient getRoute + putRoute. */
  onSyncModels?: (drafts: ModelSyncDraft[]) => Promise<void>
  onOpenView?: (view: WorkspaceView) => void
  onClose: () => void
}

/** Multi-select mapping from control-plane /v1/models to public model names. */
export function ModelSyncDialog({
  namespace, poolName, poolRevision, upstreamModel, models: probeModels, entries, routes = [],
  client, onSyncModels, onOpenView, onClose,
}: ModelSyncDialogProps) {
  const { copy } = useFormCopy()
  const review = useRouteReview(client, routes)
  const models = [...new Set(probeModels)]
  const [entryId, setEntryId] = useState(entries[0] ?? '')
  const [weight, setWeight] = useState(100)
  const [selected, setSelected] = useState<Record<string, boolean>>(() =>
    Object.fromEntries(models.map((model) => [model, !upstreamModel || model === upstreamModel])),
  )
  const [mapping, setMapping] = useState<Record<string, string>>(() =>
    Object.fromEntries(models.map((model) => [model, model])),
  )
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [done, setDone] = useState(false)
  const chosen = models.filter((model) => selected[model])

  function toggle(model: string, enabled: boolean) {
    setSelected((prev) => ({ ...prev, [model]: enabled }))
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (busy || done) return
    setError(null)
    if (!entryId) {
      setError(copy('Select a target entry.'))
      return
    }
    if (!chosen.length) {
      setError(copy('Select at least one upstream model.'))
      return
    }
    const drafts: ModelSyncDraft[] = chosen.map((model) => {
      const key = (mapping[model] ?? model).trim()
      return {
        namespace,
        entryId,
        routeKey: key,
        spec: {
          model: key,
          operationId: 'openai.chat',
          targets: [{ pool: poolName, weight: Number.isFinite(weight) ? Math.max(0, weight) : 100 }],
          l1Pipeline: {},
        },
      }
    })
    const keys = new Set(drafts.map((draft) => draft.routeKey))
    if (keys.size !== drafts.length) {
      setError(copy('Public model names must be unique in one batch.'))
      return
    }
    if (drafts.some((draft) => !isSegment(draft.routeKey))) {
      setError(copy('Use public names without spaces or slashes.'))
      return
    }
    setBusy(true)
    try {
      const pool = await client?.getPool(namespace, poolName)
      if (pool && (pool.meta.namespace !== namespace || pool.meta.name !== poolName ||
          pool.spec.kind !== 'external' || (poolRevision && pool.meta.revision !== poolRevision))) {
        throw new Error(copy('The pool changed. Refresh and probe again.'))
      }
      const fixed = pool ? pool.spec.upstreamModel : upstreamModel
      if (fixed && chosen.some(model => model !== fixed)) {
        throw new Error(copy('This pool forwards all requests to {0}. Only that model can be synced.', fixed))
      }
      if (!fixed && chosen.some((model, index) => model !== drafts[index].routeKey)) {
        throw new Error(copy('Aliases require a pool already bound to that upstream model. Sync never changes the pool.'))
      }
      const writes = await review.prepare(drafts)
      if (!writes) return
      await writeDrafts(writes)
      setDone(true)
    } catch (err) {
      review.reset()
      setError(err instanceof AdminAPIError && err.status === 412
        ? copy('The route changed. Review it again before writing.')
        : err instanceof Error ? err.message : copy('Route draft write failed.'))
    } finally {
      setBusy(false)
    }
  }

  async function writeDrafts(drafts: ModelSyncDraft[]) {
    if (onSyncModels) {
      await onSyncModels(drafts)
      return
    }
    if (!client) throw new Error(copy('Admin client is not available for model sync.'))
    for (const draft of drafts) {
      await client.putRoute(draft.namespace, draft.entryId, draft.routeKey, draft.spec, draft.ifMatch)
    }
  }

  return (
    <EditorDialog
      open
      wide
      busy={busy}
      danger={Boolean(review.notice)}
      title={copy('Sync models → route drafts')}
      subtitle={copy('{0} · {1} · {2} model(s) returned by the control-plane probe.', poolName, namespace, models.length)}
      step={copy('Step 2 of 2 · map upstream models to public model names')}
      titleId="model-sync-title"
      testId="model-sync-dialog"
      onSubmit={submit}
      primaryLabel={review.confirmLabel ?? copy('Write route drafts')}
      primaryDisabled={done || !chosen.length || !entries.length}
      secondaryLabel={copy('Cancel')}
      footerNote={copy('Writes use PUT /entries/{id}/routes/{key} with If-Match on existing revisions. Drafts are not live until published.')}
      onClose={onClose}
    >
      <fieldset className="stack gap-4" disabled={busy || done} data-testid="model-sync-form" onChange={() => { review.reset(); setError(null) }}>
        {review.notice}
        <div className="grid-2">
          <label>
            {copy('Target entry')}
            <select value={entryId} onChange={(event) => setEntryId(event.target.value)} data-testid="field-sync-entry" required>
              <option value="">{entries.length ? copy('Select an entry') : copy('Create an entry first')}</option>
              {entries.map((entry) => <option key={entry} value={entry}>{entry}</option>)}
            </select>
          </label>
          <label>
            {copy('Default weight')}
            <input type="number" min={0} value={weight} onChange={(event) => setWeight(Number(event.target.value))} data-testid="field-sync-weight" />
          </label>
        </div>
        <p className="hint">{copy('Upstream model → public model name. The pool is fixed to')} <code>{poolName}</code>{copy('; weight 0 is failover-only.')}</p>
        <p className="hint">{upstreamModel
          ? copy('This pool forwards all requests to {0}. Only that model can be synced.', upstreamModel)
          : copy('Aliases require a pool already bound to that upstream model. Sync never changes the pool.')}</p>
        {models.length ? (
          <div className="overflow-x-auto rounded-lg border border-slate-200">
            <table className="data-table" data-testid="model-sync-mapping">
              <thead>
                <tr>
                  <th scope="col">{copy('Select')}</th>
                  <th scope="col">{copy('Upstream model')}</th>
                  <th scope="col">{copy('Public model name')}</th>
                </tr>
              </thead>
              <tbody>
                {models.map((model, index) => (
                  <tr key={model}>
                    <td>
                      <input
                        type="checkbox"
                        disabled={Boolean(upstreamModel && upstreamModel !== model)}
                        checked={Boolean(selected[model])}
                        aria-label={copy('Select {0}', model)}
                        data-testid={`sync-model-${index}`}
                        onChange={(event) => toggle(model, event.target.checked)}
                      />
                    </td>
                    <td><code className="wrap-anywhere">{model}</code></td>
                    <td>
                      <input
                        disabled={!selected[model]}
                        value={mapping[model] ?? model}
                        aria-label={copy('Public name for {0}', model)}
                        data-testid={`sync-model-name-${index}`}
                        onChange={(event) => setMapping((prev) => ({ ...prev, [model]: event.target.value }))}
                      />
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <p className="warn" role="status">{copy('The probe returned no model IDs. Save the pool and try the probe again.')}</p>
        )}
        {error ? <p className="error" role="alert">{error}</p> : null}
      </fieldset>
      {done ? (
        <div className="ok stack gap-2" role="status" data-testid="model-sync-done">
          <p>{copy('Drafts written. Go to Releases to preview and publish; nothing is live yet.')}</p>
          {onOpenView ? (
            <button type="button" className="btn" data-testid="model-sync-go-releases" onClick={() => { onClose(); onOpenView('publish') }}>
              {copy('Go to Releases')}
            </button>
          ) : null}
        </div>
      ) : null}
    </EditorDialog>
  )
}
