import { useFormCopy } from '../formCopy'
import { useState, type FormEvent } from 'react'
import type { AdminClient } from '../../api/client'
import { AdminAPIError } from '../../api/client'
import type { ListedResource, ModelRouteSpec } from '../../api/types'
import type { WorkspaceView } from '../SideNav'
import { EditorDialog } from '../EditorDialog'

/** One PUT /admin/v1/namespaces/{ns}/entries/{id}/routes/{key} draft write. */
export interface ModelSyncDraft {
  namespace: string
  entryId: string
  routeKey: string
  spec: ModelRouteSpec
  /** Set for updates so Admin can enforce If-Match / Revision. */
  ifMatch?: string
}

export interface ModelSyncDialogProps {
  namespace: string
  poolName: string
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
  namespace, poolName, models, entries, routes = [], client, onSyncModels, onOpenView, onClose,
}: ModelSyncDialogProps) {
  const { copy } = useFormCopy()
  const [entryId, setEntryId] = useState(entries[0] ?? '')
  const [weight, setWeight] = useState(100)
  const [selected, setSelected] = useState<Record<string, boolean>>(() =>
    Object.fromEntries(models.map((model) => [model, true])),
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
    if (busy) return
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
      const key = (mapping[model] ?? model).trim() || model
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
    setBusy(true)
    try {
      await writeDrafts(drafts)
      setDone(true)
    } catch (err) {
      setError(err instanceof Error ? err.message : copy('Route draft write failed.'))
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
      let spec = draft.spec
      let ifMatch: string | undefined
      try {
        const existing = await client.getRoute(draft.namespace, draft.entryId, draft.routeKey)
        ifMatch = existing.meta.revision
        spec = { ...existing.spec, model: draft.spec.model, targets: draft.spec.targets }
      } catch (err) {
        // A missing route is a create (PUT without If-Match); other errors must surface.
        if (!(err instanceof AdminAPIError) || err.status !== 404 || existingListedRoute(routes, draft)) throw err
      }
      await client.putRoute(draft.namespace, draft.entryId, draft.routeKey, spec, ifMatch)
    }
  }

  return (
    <EditorDialog
      open
      wide
      busy={busy}
      title={copy('Sync models → route drafts')}
      subtitle={copy('{0} · {1} · {2} model(s) returned by the control-plane probe.', poolName, namespace, models.length)}
      step={copy('Step 2 of 2 · map upstream models to public model names')}
      titleId="model-sync-title"
      testId="model-sync-dialog"
      onSubmit={submit}
      primaryLabel={copy('Write route drafts')}
      primaryDisabled={!chosen.length || !entries.length}
      secondaryLabel={copy('Cancel')}
      footerNote={copy('Writes use PUT /entries/{id}/routes/{key} with If-Match on existing revisions. Drafts are not live until published.')}
      onClose={onClose}
    >
      <fieldset className="stack gap-4" disabled={busy} data-testid="model-sync-form">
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
                        checked={Boolean(selected[model])}
                        aria-label={copy('Select {0}', model)}
                        data-testid={`sync-model-${index}`}
                        onChange={(event) => toggle(model, event.target.checked)}
                      />
                    </td>
                    <td><code className="wrap-anywhere">{model}</code></td>
                    <td>
                      <input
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
      </fieldset>
    </EditorDialog>
  )
}

function existingListedRoute(routes: ListedResource[], draft: ModelSyncDraft): ListedResource | undefined {
  return routes.find((route) => route.kind === 'route' &&
    route.meta.namespace === draft.namespace &&
    route.meta.name === draft.routeKey &&
    route.summary.includes(`entry=${draft.entryId}`))
}
