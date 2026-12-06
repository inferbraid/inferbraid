import { useState, type FormEvent } from 'react'
import type { ModelRoute, ModelRouteSpec, RouteTarget } from '../api/types'
import {
  buildL1Pipeline,
  failoverMaxAttempts,
  l1PresetById,
  l1PresetForPipeline,
  l1Presets,
  maxEditableL1FailoverAttempts,
  withCurrent,
} from '../lib/catalog'
import { retainDraftOnConflict, type ConflictState } from '../lib/conflicts'
import { SourceBadge } from './SourceBadge'

export interface RouteFormProps {
  route: ModelRoute
  pools?: string[]
  onSave: (spec: ModelRouteSpec, ifMatch: string) => Promise<ModelRoute>
  disabled?: boolean
}

export function RouteForm({ route, pools = [], onSave, disabled }: RouteFormProps) {
  const [draft, setDraft] = useState<ModelRouteSpec>({
    ...route.spec,
    targets: route.spec.targets?.length ? route.spec.targets.map((target) => ({ ...target })) : [{ pool: '', weight: 100 }],
  })
  const [revision, setRevision] = useState(route.meta.revision)
  const [conflict, setConflict] = useState<ConflictState<ModelRouteSpec> | null>(null)
  const [busy, setBusy] = useState(false)
  const [formError, setFormError] = useState<string | null>(null)
  const [saved, setSaved] = useState(false)
  const targets = draft.targets?.length ? draft.targets : [{ pool: '', weight: 100 }]
  const poolOptions = withCurrent(pools, targets.map((target) => target.pool))
  const [l1Preset, setL1Preset] = useState(() => l1PresetForPipeline(draft.l1Pipeline, targets))
  const [maxAttempts, setMaxAttempts] = useState(() => failoverMaxAttempts(route.spec.l1Pipeline))
  const l1Options = withCurrent(l1Presets.map((preset) => preset.id), [l1Preset])

  async function handleSubmit(e: FormEvent) {
    e.preventDefault()
    if (!draft.operationId?.trim()) {
      setFormError('operationId is required')
      return
    }
    const nextTargets = targets
      .map((target) => ({ pool: target.pool.trim(), weight: Number(target.weight) || 0 }))
      .filter((target) => target.pool)
    if (!nextTargets.length) {
      setFormError('Select at least one backend pool')
      return
    }
    if (!draft.model?.trim() && !draft.routeKey?.trim()) {
      setFormError('Enter a model name or route key')
      return
    }
    setBusy(true)
    setFormError(null)
    try {
      const next: ModelRouteSpec = {
        ...draft,
        targets: nextTargets,
        l1Pipeline: l1Preset === 'custom'
          ? (draft.l1Pipeline ?? {})
          : buildL1Pipeline(l1Preset, nextTargets, { maxAttempts }),
      }
      const savedRoute = await onSave(next, revision)
      setRevision(savedRoute.meta.revision)
      setDraft({ ...savedRoute.spec })
      setL1Preset(l1PresetForPipeline(savedRoute.spec.l1Pipeline, savedRoute.spec.targets ?? []))
      setMaxAttempts(failoverMaxAttempts(savedRoute.spec.l1Pipeline))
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
    <form className="stack" onSubmit={handleSubmit} aria-busy={busy} data-testid="route-form">
      <div className="mb-1">
        <div className="flex flex-wrap items-center gap-2">
          <h3 className="wrap-anywhere">{route.meta.name}</h3>
          <SourceBadge source={route.meta.source} />
        </div>
        <p className="muted mt-1 text-xs">
          Model route · {route.meta.namespace} · entry <code>{route.entryId}</code> ·{' '}
          <code data-testid="route-revision">{revision}</code>
        </p>
      </div>
      <label>
        Model name
        <input
          value={draft.model ?? ''}
          disabled={disabled || busy}
          onChange={(ev) => {
            setDraft((prev) => ({ ...prev, model: ev.target.value || undefined }))
            setSaved(false)
          }}
          data-testid="field-route-model"
        />
      </label>
      <label>
        Route key
        <input
          value={draft.routeKey ?? ''}
          disabled={disabled || busy}
          onChange={(ev) => {
            setDraft((prev) => ({ ...prev, routeKey: ev.target.value || undefined }))
            setSaved(false)
          }}
        />
      </label>
      <label>
        Operation ID
        <input
          value={draft.operationId}
          disabled={disabled || busy}
          onChange={(ev) => {
            setDraft((prev) => ({ ...prev, operationId: ev.target.value }))
            setSaved(false)
          }}
          data-testid="field-route-operation"
        />
      </label>
      <div className="stack">
        <p className="font-medium">Backend pools</p>
        <p className="muted text-xs">Weights choose the pool (L1). Weight 0 stays out of normal traffic and is only a fallback target.</p>
        {targets.map((target, index) => (
          <div className="grid grid-cols-[minmax(0,1fr)_6rem_auto] items-end gap-2" key={`${target.pool}-${index}`}>
            <label>
              {index === 0 ? 'Backend pool' : `Pool ${index + 1}`}
              <select
                value={target.pool}
                disabled={disabled || busy || poolOptions.length === 0}
                data-testid={index === 0 ? 'field-route-pool' : `field-route-pool-${index}`}
                onChange={(ev) => updateTarget(index, { pool: ev.target.value })}
              >
                <option value="">{poolOptions.length ? 'Select a pool' : 'Create a pool first'}</option>
                {poolOptions.map((pool) => <option key={pool} value={pool}>{pool}</option>)}
              </select>
            </label>
            <label>
              Weight
              <input
                type="number"
                min={0}
                value={target.weight}
                disabled={disabled || busy}
                onChange={(ev) => updateTarget(index, { weight: Number(ev.target.value) })}
              />
            </label>
            {targets.length > 1 ? (
              <button type="button" className="btn" disabled={disabled || busy} onClick={() => removeTarget(index)}>Remove</button>
            ) : <span />}
          </div>
        ))}
        <button
          type="button"
          className="btn"
          disabled={disabled || busy || poolOptions.length === 0}
          onClick={() => updateTargets([...targets, { pool: '', weight: 0 }])}
        >
          Add pool target
        </button>
      </div>
      <label>
        L1 scheduling
        <select
          value={l1Preset}
          disabled={disabled || busy}
          data-testid="field-route-l1-preset"
          onChange={(ev) => {
            setL1Preset(ev.target.value)
            setSaved(false)
          }}
        >
          {l1Options.map((id) => {
            const preset = l1PresetById(id)
            return (
              <option value={id} key={id}>
                {preset?.label ?? 'Custom L1 pipeline (preserved)'}
              </option>
            )
          })}
        </select>
      </label>
      <p className="muted text-xs">
        {l1PresetById(l1Preset)?.description
          ?? 'This pipeline is kept as-is unless you choose a preset to replace it.'}
      </p>
      {l1Preset === 'weights-failover' ? (
        <div className="stack gap-2">
          {targets.filter((target) => target.pool.trim()).length < 2 ? (
            <p className="warn text-xs" role="status" data-testid="failover-pool-hint">
              Failover needs at least 2 backend pools (for example primary weight 100 and fallback weight 0). Add another pool target above.
            </p>
          ) : null}
          <label>
            Failover max attempts
            <input
              type="number"
              min={1}
              max={maxEditableL1FailoverAttempts}
              value={maxAttempts}
              disabled={disabled || busy}
              data-testid="field-route-failover-attempts"
              onChange={(ev) => {
                setMaxAttempts(Math.max(1, Number(ev.target.value) || 1))
                setSaved(false)
              }}
            />
          </label>
        </div>
      ) : null}
      {conflict ? (
        <p className="warn" role="alert" data-testid="conflict-banner">
          Version conflict ({conflict.code}). Your input was kept; refresh intentionally if you want the
          server copy. Server revision hint: {conflict.serverRevision ?? 'unknown'}.
        </p>
      ) : null}
      {formError && !conflict ? <p className="error" role="alert">{formError}</p> : null}
      {saved ? <p className="ok" role="status">Draft saved. Publish a release to apply the change.</p> : null}
      <div className="border-t border-slate-200 pt-3">
        <button type="submit" className="btn btn-primary" disabled={disabled || busy}>
          {busy ? 'Saving…' : 'Save draft'}
        </button>
      </div>
    </form>
  )

  function updateTarget(index: number, patch: Partial<RouteTarget>) {
    const next = targets.map((target, item) => item === index ? { ...target, ...patch } : target)
    updateTargets(next)
  }

  function removeTarget(index: number) {
    updateTargets(targets.filter((_, item) => item !== index))
  }

  function updateTargets(next: RouteTarget[]) {
    setDraft((prev) => ({ ...prev, targets: next }))
    setSaved(false)
  }
}
