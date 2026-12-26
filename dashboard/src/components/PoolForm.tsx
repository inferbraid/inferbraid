import { useFormCopy } from './formCopy'
import { useState, type FormEvent } from 'react'
import type {
  BackendPool, BackendPoolSpec, BuiltinPluginInfo, Endpoint, ProbeUpstreamResponse, StagePipeline,
} from '../api/types'
import { l2PresetForPipeline, l2Presets, withCurrent } from '../lib/catalog'
import { newEndpointID } from '../lib/createResource'
import { retainDraftOnConflict, type ConflictState } from '../lib/conflicts'
import { METRICS_STAGE } from '../lib/pluginSchema'
import { isCrdSource } from '../lib/sources'
import { validateBackendPoolSpec } from '../lib/validation'
import { L2StageEditor } from './L2StageEditor'
import { PluginMountSelector } from './common/PluginMountSelector'
import { SourceBadge } from './SourceBadge'
import { NameSelect } from './NameSelect'

export interface PoolFormProps {
  pool: BackendPool
  credentials?: string[]
  builtinPlugins?: BuiltinPluginInfo[]
  onSave: (spec: BackendPoolSpec, ifMatch: string) => Promise<BackendPool>
  onProbeUpstream?: (poolName: string) => Promise<ProbeUpstreamResponse>
  disabled?: boolean
}

const CONTROL_PLANE_UNREACHABLE = 'control_plane_network_unreachable'

export function PoolForm({ pool, credentials = [], builtinPlugins, onSave, onProbeUpstream, disabled }: PoolFormProps) {
  const { copy } = useFormCopy()
  const [draft, setDraft] = useState<BackendPoolSpec>({ ...pool.spec })
  const [revision, setRevision] = useState(pool.meta.revision)
  const [conflict, setConflict] = useState<ConflictState<BackendPoolSpec> | null>(null)
  const [busy, setBusy] = useState(false)
  const [formError, setFormError] = useState<string | null>(null)
  const [saved, setSaved] = useState(false)
  const [probing, setProbing] = useState(false)
  const [probeResult, setProbeResult] = useState<ProbeUpstreamResponse | null>(null)
  const [probeError, setProbeError] = useState<string | null>(null)
  const endpoints = draft.staticEndpoints ?? []
  const readOnlySource = isCrdSource(pool.meta.source)
  const locked = disabled || busy || readOnlySource
  const credentialOptions = withCurrent(credentials, [draft.credentialRef])
  const customL2 = Object.keys(draft.l2Pipeline ?? {}).length > 0 && l2PresetForPipeline(draft.l2Pipeline) === 'custom'
  const selfHosted = draft.kind === 'self_hosted'

  function patch(patchValue: Partial<BackendPoolSpec>) {
    setDraft((prev) => ({ ...prev, ...patchValue }))
    setSaved(false)
  }

  function setEndpoints(next: Endpoint[]) {
    patch({ staticEndpoints: next })
  }

  function updateEndpoint(index: number, patchValue: Partial<Endpoint>) {
    const next = [...(draft.staticEndpoints ?? [])]
    if (next[index]) next[index] = { ...next[index], ...patchValue }
    else next.push({ id: newEndpointID(next), generation: '1', address: '', selectable: true, ...patchValue })
    setEndpoints(next)
  }

  function addEndpoint() {
    if (!selfHosted) return
    setEndpoints([...(draft.staticEndpoints ?? []), { id: newEndpointID(draft.staticEndpoints ?? []), generation: '1', address: '', selectable: true }])
  }

  function removeEndpoint(index: number) {
    setEndpoints((draft.staticEndpoints ?? []).filter((_, item) => item !== index))
  }

  async function handleSubmit(e: FormEvent) {
    e.preventDefault()
    if (locked) return
    const staticEndpoints = (draft.staticEndpoints ?? [])
      .map((endpoint) => ({ ...endpoint, address: endpoint.address.trim() }))
      .filter((endpoint) => endpoint.address)
      .slice(0, selfHosted ? undefined : 1)
    if (staticEndpoints.length === 0) {
      setFormError(copy("At least one endpoint URL is required"))
      return
    }
    if (selfHosted && !draft.upstreamModel?.trim()) {
      setFormError(copy("upstreamModel is required for self-hosted pools"))
      return
    }
    const next: BackendPoolSpec = {
      ...draft,
      l2Pipeline: draft.l2Pipeline ?? {},
      staticEndpoints,
    }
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
        setFormError(err instanceof Error ? err.message : copy("save failed"))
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
          {copy("Backend pool ·")} {pool.meta.namespace} · <code data-testid="pool-revision">{revision}</code>
        </p>
      </div>
      {readOnlySource ? (
        <p className="warn" role="status" data-testid="crd-readonly-warning">
          {copy("This resource is managed by a Kubernetes CRD (source.kind = crd). It is read-only here; change the CRD source for lasting edits. Admin edits may be overwritten on reconcile.")}
        </p>
      ) : null}
      <label>
        {copy("Pool type")}
        <select
          value={draft.kind}
          disabled={locked || customL2 || Boolean(draft.metricsCollectors?.length)}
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
              {kind === 'self_hosted' ? copy("Self-hosted") : kind === 'external' ? copy("External API") : kind}
            </option>
          ))}
        </select>
      </label>

      {selfHosted ? (
        <p className="muted text-xs rounded-lg border border-slate-200 bg-slate-50 p-3" data-testid="self-hosted-hint">
          {copy("Self-hosted: one")} <code>upstreamModel</code> {copy("sent upstream, multiple replica endpoints, Metrics collectors and publishable L2 stages. Sync Models is not available: replica addresses are not public model names.")}
        </p>
      ) : (
        <p className="warn text-xs" data-testid="external-hint">
          {copy("External API: one HTTPS base URL plus an upstream credential reference. L2 is skipped entirely. After a successful control-plane probe, use the pool row")} <strong>{copy("Sync")}</strong> {copy("action to create route drafts.")}
        </p>
      )}

      {selfHosted ? (
        <>
          <L2StageEditor
            pipeline={draft.l2Pipeline ?? {}}
            builtinPlugins={builtinPlugins}
            disabled={locked || customL2}
            onChange={(l2Pipeline) => patch({ l2Pipeline })}
          />
          <PluginMountSelector
            label={copy("Metrics collectors (catalog-driven)")}
            catalog={builtinPlugins}
            category="metrics"
            stages={[METRICS_STAGE]}
            mounts={draft.metricsCollectors ?? []}
            onChange={(mounts) => patch({ metricsCollectors: mounts })}
            disabled={locked}
            description={copy("Publishable metrics_collector / CollectSignals plugins write KV and load signals into the data-plane runtime view.")}
            testId="pool-metrics-collectors"
          />
        </>
      ) : null}

      <p className="muted text-xs">
        {copy("Protocol")} <code>{draft.protocol?.active || 'openai-chat@builtin'}</code> {copy("(fixed in this console; change via Admin API if needed).")}
      </p>
      <label>
        {copy("Upstream model")}
        <input
          value={draft.upstreamModel ?? ''}
          disabled={locked}
          data-testid={selfHosted ? 'field-pool-upstream-model' : undefined}
          onChange={(ev) => patch({ upstreamModel: ev.target.value || undefined })}
        />
      </label>
      <p className="hint" data-testid="pool-upstream-model-hint">
        {selfHosted
          ? copy("Required for self-hosted pools: this is the model name sent to every replica; public names live in ModelRoute.")
          : copy("Optional rewrite for external upstreams. Public model names are declared in ModelRoute.")}
      </p>
      <NameSelect
        label={copy("Credential name")}
        values={credentialOptions}
        value={draft.credentialRef ?? ''}
        allowEmpty
        emptyLabel={copy("No upstream authentication")}
        disabled={locked}
        testId="field-pool-credential"
        hint={credentials.length === 0 ? copy("No credentials in this namespace. Create one before selecting it.") : copy("Same namespace only.")}
        onChange={(credentialRef) => patch({
          credentialRef: credentialRef || undefined,
          upstreamAuth: credentialRef ? 'credential' : 'none',
        })}
      />
      <div className="stack">
        <p className="font-medium">{selfHosted ? copy("Replica endpoints") : copy("Upstream base URL")}</p>
        <p className="muted text-xs">
          {selfHosted
            ? copy("Every selectable endpoint is a candidate for in-pool L2 scheduling; IDs are stable identities.")
            : copy("External pools use exactly one HTTPS upstream base.")}
        </p>
        {(endpoints.length ? (selfHosted ? endpoints : endpoints.slice(0, 1)) : [{ id: 'primary', generation: '1', address: '', selectable: true }]).map((endpoint, index) => (
          <div className="stack gap-2 rounded-lg border border-slate-200 p-3" key={`${endpoint.id}-${index}`} data-testid={`pool-endpoint-row-${index}`}>
            <div className="flex items-end gap-2">
              <label className="min-w-0 flex-1">
                {index === 0 ? copy("Endpoint URL") : copy("Endpoint {0}", index + 1)}
                <input
                  value={endpoint.address}
                  disabled={locked}
                  placeholder="https://models.example.test"
                  onChange={(ev) => updateEndpoint(index, { address: ev.target.value })}
                  data-testid={index === 0 ? 'field-pool-endpoint' : `field-pool-endpoint-${index}`}
                />
              </label>
              {selfHosted && endpoints.length > 1 ? (
                <button type="button" className="btn" disabled={locked} onClick={() => removeEndpoint(index)} data-testid={`remove-pool-endpoint-${index}`}>
                  {copy("Remove")}
                </button>
              ) : null}
            </div>
            {selfHosted ? (
              <div className="grid gap-2 sm:grid-cols-2">
                <label>
                  {copy("Endpoint ID")}
                  <input
                    value={endpoint.id}
                    disabled={locked}
                    data-testid={`field-pool-endpoint-id-${index}`}
                    onChange={(ev) => updateEndpoint(index, { id: ev.target.value })}
                  />
                </label>
                <label className="choice">
                  <input
                    type="checkbox"
                    checked={endpoint.selectable}
                    disabled={locked}
                    data-testid={`field-pool-endpoint-selectable-${index}`}
                    onChange={(ev) => updateEndpoint(index, { selectable: ev.target.checked })}
                  />
                  <span>{copy("Selectable for in-pool routing")}</span>
                </label>
              </div>
            ) : null}
          </div>
        ))}
        {selfHosted ? (
          <button type="button" className="btn" disabled={locked} onClick={addEndpoint} data-testid="add-pool-endpoint">
            {copy("Add endpoint")}
          </button>
        ) : null}
        {onProbeUpstream ? (
          <div className="stack gap-2 border-t border-slate-200 pt-3">
            <p className="font-medium text-sm">{copy("Probe upstream")}</p>
            <p className="muted text-xs">{copy("Runs from the control-plane network using the saved pool declaration when possible.")}</p>
            <button
              type="button"
              className="btn btn-secondary w-fit"
              data-testid="pool-probe-upstream"
              disabled={locked || probing}
              onClick={() => {
                if (!onProbeUpstream) return
                setProbing(true)
                setProbeError(null)
                void onProbeUpstream(pool.meta.name)
                  .then((response) => setProbeResult(response))
                  .catch((err) => setProbeError(err instanceof Error ? err.message : copy("Probe failed")))
                  .finally(() => setProbing(false))
              }}
            >
              {probing ? copy("Probing…") : copy("Probe from control plane")}
            </button>
            {probeResult ? (
              <div className="stack gap-1 text-sm" data-testid="pool-probe-result" role="status">
                <p>
                  <span className="badge badge-neutral" data-testid="pool-probe-origin">
                    probeOrigin: {probeResult.probeOrigin || 'control-plane'}
                  </span>{' '}
                  {probeResult.ok ? 'OK' : copy("Failed")} · {probeResult.statusCode ?? '—'} ·{' '}
                  {probeResult.latencyMs ?? '—'} {copy("ms ·")} {probeResult.modelCount ?? probeResult.models?.length ?? 0} {copy("models")}
                </p>
                {!probeResult.ok ? (
                  <p className={probeResult.errorCode === CONTROL_PLANE_UNREACHABLE ? 'warn' : 'error'} data-testid="pool-probe-failure">
                    {probeResult.errorCode === CONTROL_PLANE_UNREACHABLE
                      ? copy("Control-plane network unreachable: the control plane cannot reach this address. This is not an upstream channel failure; forwarding happens on the data plane.")
                      : copy("Failed: {0}", probeResult.errorCode ?? copy("unknown"))}
                  </p>
                ) : (
                  <p className="hint">{copy("A successful probe does not prove that the data plane can forward after publishing.")}</p>
                )}
              </div>
            ) : null}
            {probeError ? <p className="error" role="alert">{probeError}</p> : null}
          </div>
        ) : null}
      </div>
      {conflict ? (
        <p className="warn" role="alert" data-testid="conflict-banner">
          {copy("Version conflict (")}{conflict.code}{copy("). Your input was kept; refresh intentionally if you want the server copy. Server revision hint:")} {conflict.serverRevision ?? copy("unknown")}.
        </p>
      ) : null}
      {formError && !conflict ? <p className="error" role="alert">{formError}</p> : null}
      {saved ? <p className="ok" role="status">{copy("Draft saved. Publish a release to apply the change.")}</p> : null}
      <div className="border-t border-slate-200 pt-3">
        <button type="submit" className="btn btn-primary" disabled={locked}>
          {busy ? copy("Saving…") : copy("Save draft")}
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
