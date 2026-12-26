import { useFormCopy } from './formCopy'
import { useState, type FormEvent } from 'react'
import type { BuiltinPluginInfo, ModelRoute, ModelRouteSpec, RouteTarget, StagePipeline } from '../api/types'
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
import { isCrdSource } from '../lib/sources'
import { PluginMountSelector } from './common/PluginMountSelector'
import { SourceBadge } from './SourceBadge'

export interface RouteFormProps {
  route: ModelRoute
  pools?: string[]
  /** Existing entries in this namespace: the owning entry is always a dropdown. */
  entries?: string[]
  builtinPlugins?: BuiltinPluginInfo[]
  onEntryChange?: (entryId: string) => void
  onSave: (spec: ModelRouteSpec, ifMatch: string) => Promise<ModelRoute>
  disabled?: boolean
}

export function RouteForm({
  route, pools = [], entries, builtinPlugins, onEntryChange, onSave, disabled,
}: RouteFormProps) {
  const { copy, known } = useFormCopy()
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
  const readOnlySource = isCrdSource(route.meta.source)
  const select = draft.l1Pipeline?.select ?? []
  const invalidSelect = !Array.isArray(select) || select.length > 1 || (select.length === 1 && !select[0]?.active)
  const locked = disabled || busy || readOnlySource || invalidSelect
  const entryOptions = withCurrent(entries ?? [], [route.entryId])

  const [baseline, setBaseline] = useState(route.spec)
  const [extraL1, setExtraL1] = useState<StagePipeline>({})

  function patchL1(patch: StagePipeline) {
    setExtraL1((prev) => ({ ...prev, ...patch }))
    setDraft((prev) => ({ ...prev, l1Pipeline: { ...(prev.l1Pipeline ?? {}), ...patch } }))
    setSaved(false)
  }

  async function handleSubmit(e: FormEvent) {
    e.preventDefault()
    if (locked || conflict) return
    if (l1Preset === 'weights-failover' &&
        (!Number.isSafeInteger(maxAttempts) || maxAttempts < 1 || maxAttempts > maxEditableL1FailoverAttempts)) {
      setFormError(copy("Failover attempts must be an integer from 1 to {0}.", maxEditableL1FailoverAttempts))
      return
    }
    if (!draft.operationId?.trim()) {
      setFormError(copy("operationId is required"))
      return
    }
    const nextTargets = targets
      .map((target) => ({ pool: target.pool.trim(), weight: Number(target.weight) || 0 }))
      .filter((target) => target.pool)
    if (!nextTargets.length) {
      setFormError(copy("Select at least one backend pool"))
      return
    }
    if (!draft.model?.trim() && !draft.routeKey?.trim()) {
      setFormError(copy("Enter a model name or route key"))
      return
    }
    setBusy(true)
    setFormError(null)
    try {
      // Preserve custom stages verbatim, including fields unknown to this client.
      const next: ModelRouteSpec = {
        ...draft,
        targets: nextTargets,
        l1Pipeline: l1Preset === 'custom'
          ? (draft.l1Pipeline ?? {})
          : { ...extraL1, ...buildL1Pipeline(l1Preset, nextTargets, { maxAttempts }) },
      }
      const savedRoute = await onSave(next, revision)
      setRevision(savedRoute.meta.revision)
      setDraft({ ...savedRoute.spec })
      setBaseline(savedRoute.spec)
      setExtraL1({})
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
        setFormError(err instanceof Error ? err.message : copy("save failed"))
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
          {copy("Model route ·")} {route.meta.namespace} {copy("· entry")} <code>{route.entryId}</code> ·{' '}
          <code data-testid="route-revision">{revision}</code>
        </p>
      </div>
      {readOnlySource ? (
        <p className="warn" role="status" data-testid="crd-readonly-warning">
          {copy("This resource is managed by a Kubernetes CRD (source.kind = crd). It is read-only here; change the CRD source for lasting edits.")}
        </p>
      ) : null}
      <label>
        {copy("Owning entry")}
        <select
          value={route.entryId}
          disabled={locked || !onEntryChange}
          data-testid="field-route-entry"
          onChange={(ev) => onEntryChange?.(ev.target.value)}
        >
          {entryOptions.map((entry) => <option key={entry} value={entry}>{entry}</option>)}
        </select>
        <span className="muted text-xs">{copy("Routes live under /entries/")}{'{id}'}/routes/{'{key}'}{copy("; the parent is always an existing entry.")}</span>
      </label>
      <label>
        {copy("Model name")}
        <input
          value={draft.model ?? ''}
          disabled={locked}
          onChange={(ev) => {
            setDraft((prev) => ({ ...prev, model: ev.target.value || undefined }))
            setSaved(false)
          }}
          data-testid="field-route-model"
        />
      </label>
      <label>
        {copy("Route key")}
        <input
          value={draft.routeKey ?? ''}
          disabled={locked}
          onChange={(ev) => {
            setDraft((prev) => ({ ...prev, routeKey: ev.target.value || undefined }))
            setSaved(false)
          }}
        />
      </label>
      <label>
        {copy("Operation ID")}
        <input
          value={draft.operationId}
          disabled={locked}
          onChange={(ev) => {
            setDraft((prev) => ({ ...prev, operationId: ev.target.value }))
            setSaved(false)
          }}
          data-testid="field-route-operation"
        />
      </label>
      <div className="stack">
        <p className="font-medium">{copy("Backend pools")}</p>
        <p className="muted text-xs" data-testid="route-weight-hint">
          {copy("Structured pool weights choose the pool (L1). Weight 0 stays out of normal traffic and is only a failover backup.")}
        </p>
        {targets.map((target, index) => (
          <div className="grid grid-cols-[minmax(0,1fr)_6rem_auto] items-end gap-2" key={`${target.pool}-${index}`}>
            <label>
              {index === 0 ? copy("Backend pool") : copy("Pool {0}", index + 1)}
              <select
                value={target.pool}
                disabled={locked || poolOptions.length === 0}
                data-testid={index === 0 ? 'field-route-pool' : `field-route-pool-${index}`}
                onChange={(ev) => updateTarget(index, { pool: ev.target.value })}
              >
                <option value="">{poolOptions.length ? copy("Select a pool") : copy("Create a pool first")}</option>
                {poolOptions.map((pool) => <option key={pool} value={pool}>{pool}</option>)}
              </select>
            </label>
            <label>
              {copy("Weight")}
              <input
                type="number"
                min={0}
                value={target.weight}
                disabled={locked}
                data-testid={index === 0 ? 'field-route-weight' : `field-route-weight-${index}`}
                onChange={(ev) => updateTarget(index, { weight: Number(ev.target.value) })}
              />
            </label>
            {targets.length > 1 ? (
              <button type="button" className="btn" disabled={locked} onClick={() => removeTarget(index)}>{copy("Remove")}</button>
            ) : <span />}
          </div>
        ))}
        <button
          type="button"
          className="btn"
          disabled={locked || poolOptions.length === 0}
          onClick={() => updateTargets([...targets, { pool: '', weight: 0 }])}
        >
          {copy("Add pool target")}
        </button>
      </div>
      <label>
        {copy("L1 scheduling")}
        <select
          value={l1Preset}
          disabled={locked || l1Preset === 'custom'}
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
                {known(preset?.label) ?? copy("Custom L1 pipeline (preserved)")}
              </option>
            )
          })}
        </select>
      </label>
      <p className="muted text-xs">
        {known(l1PresetById(l1Preset)?.description)
          ?? copy("Custom stage order and configuration are preserved. Preset replacement is disabled.")}
      </p>
      {invalidSelect ? <p role="alert">{copy("Read-only. Expected at most one explicit L1 Select mount.")}</p>
        : select.length ? <p>{copy("L1 Select ·")} {select[0].active} {copy("(preserved)")}</p> : null}
      <PluginMountSelector
        label={copy("Request admission")}
        catalog={builtinPlugins}
        category="l1"
        stages={['RequestAdmit']}
        mounts={draft.requestAdmitPipeline ?? []}
        onChange={requestAdmitPipeline => { setDraft({ ...draft, requestAdmitPipeline }); setSaved(false) }}
        disabled={locked}
        testId="request-admission"
      />
      <PluginMountSelector
        label={copy("L1 Filter plugins (catalog-driven)")}
        catalog={builtinPlugins}
        category="l1"
        stages={['Filter']}
        mounts={draft.l1Pipeline?.filter ?? []}
        onChange={(mounts) => patchL1({ filter: mounts })}
        disabled={locked}
        description={copy("Only publishable L1 plugins declaring the Filter stage appear here; configuration uses the same Schema editor as the plugin center.")}
        testId="route-l1-mounts"
      />
      {l1Preset === 'weights-failover' ? (
        <div className="stack gap-2">
          {targets.filter((target) => target.pool.trim()).length < 2 ? (
            <p className="warn text-xs" role="status" data-testid="failover-pool-hint">
              {copy("Failover needs at least 2 backend pools (for example primary weight 100 and fallback weight 0). Add another pool target above.")}
            </p>
          ) : null}
          <label>
            {copy("Failover max attempts")}
            <input
              type="number"
              min={1}
              max={maxEditableL1FailoverAttempts}
              value={maxAttempts}
              disabled={locked}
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
          {copy("Version conflict (")}{conflict.code}{copy("). Your input was kept; refresh intentionally if you want the server copy. Server revision hint:")} {conflict.serverRevision ?? copy("unknown")}.
        </p>
      ) : null}
      {formError && !conflict ? <p className="error" role="alert">{formError}</p> : null}
      {saved ? <p className="ok" role="status">{copy("Draft saved. Publish a release to apply the change.")}</p> : null}
      <div className="border-t border-slate-200 pt-3">
        <button type="button" className="btn" disabled={locked || Boolean(conflict)} onClick={() => {
          setDraft(baseline)
          setExtraL1({})
          setL1Preset(l1PresetForPipeline(baseline.l1Pipeline, baseline.targets ?? []))
          setMaxAttempts(failoverMaxAttempts(baseline.l1Pipeline))
          setFormError(null)
          setSaved(false)
        }}>{copy("Discard edits")}</button>
        {conflict && <button className="btn" type="button" onClick={() => window.location.reload()}>{copy("Reload and review")}</button>}
        <button type="submit" className="btn btn-primary" disabled={locked || Boolean(conflict)}>
          {busy ? copy("Saving…") : copy("Save draft")}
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
