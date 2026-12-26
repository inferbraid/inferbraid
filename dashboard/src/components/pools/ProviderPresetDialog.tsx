import { useFormCopy } from '../formCopy'
import { useEffect, useState, type FormEvent } from 'react'
import type { BackendPoolSpec, BuiltinPluginInfo, Endpoint, ListedResource, StagePipeline } from '../../api/types'
import { knownNamespaces, namesInNamespace, withCurrent } from '../../lib/catalog'
import { newEndpointID } from '../../lib/createResource'
import {
  buildPresetResource, defaultL2Pipeline, defaultMetricsCollectors,
  providerPresetById, providerPresets, type ProviderPreset,
} from '../../lib/providerPresets'
import { validateBackendPoolSpec } from '../../lib/validation'
import { EditorDialog } from '../EditorDialog'
import { L2StageEditor } from '../L2StageEditor'
import { NameSelect } from '../NameSelect'
import { PluginMountSelector } from '../common/PluginMountSelector'
import { METRICS_STAGE } from '../../lib/pluginSchema'

export interface ProviderPresetDialogProps {
  resources: ListedResource[]
  builtinPlugins?: BuiltinPluginInfo[]
  /** When set, the dialog starts directly in the prefilled pool editor step. */
  initialPreset?: ProviderPreset | string
  onCreate: (resource: ReturnType<typeof buildPresetResource>) => Promise<void>
  onClose: () => void
}

/** Single EditorDialog with sub-steps: no dialog stacking. */
export function ProviderPresetDialog({
  resources, builtinPlugins, initialPreset, onCreate, onClose,
}: ProviderPresetDialogProps) {
  const { copy, known } = useFormCopy()
  const starting = typeof initialPreset === 'string' ? providerPresetById(initialPreset) : initialPreset
  const [preset, setPreset] = useState<ProviderPreset | null>(starting ?? null)
  const [step, setStep] = useState<'presets' | 'edit'>(starting ? 'edit' : 'presets')
  const namespaces = knownNamespaces(resources)
  const [namespace, setNamespace] = useState(namespaces.includes('default') ? 'default' : namespaces[0] ?? 'default')
  const [name, setName] = useState(starting?.defaultName ?? '')
  const [address, setAddress] = useState(starting?.address ?? '')
  const [upstreamModel, setUpstreamModel] = useState(starting?.upstreamModel ?? '')
  const [credentialRef, setCredentialRef] = useState('')
  const [endpoints, setEndpoints] = useState<Endpoint[]>(() => starting?.group === 'self_hosted'
    ? [{ id: newEndpointID(), generation: '1', address: starting.address, selectable: true }] : [])
  const [metrics, setMetrics] = useState(() => defaultMetricsCollectors(builtinPlugins))
  const [l2Pipeline, setL2Pipeline] = useState<StagePipeline>(() => defaultL2Pipeline(builtinPlugins))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    if (!starting) return
    applyPreset(starting)
    setStep('edit')
    // Preset changes are explicit user actions; only react to a new dialog identity.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [starting?.id])

  const credentials = namesInNamespace(resources, 'credential', namespace)
  const external = preset?.group === 'external'

  function applyPreset(next: ProviderPreset) {
    setPreset(next)
    setName(next.defaultName)
    setAddress(next.address)
    setUpstreamModel(next.upstreamModel ?? '')
    setCredentialRef('')
    setEndpoints(next.group === 'self_hosted'
      ? [{ id: newEndpointID(), generation: '1', address: next.address, selectable: true }]
      : [])
    setMetrics(defaultMetricsCollectors(builtinPlugins))
    setL2Pipeline(defaultL2Pipeline(builtinPlugins))
    setError(null)
    setStep('edit')
  }

  function updateEndpoint(index: number, patch: Partial<Endpoint>) {
    setEndpoints((prev) => prev.map((item, at) => at === index ? { ...item, ...patch } : item))
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!preset || busy) return
    setError(null)
    if (!/^[^\s/\\]+$/u.test(name) || name === '.' || name === '..') {
      setError(copy("Enter a resource name without spaces or slashes."))
      return
    }
    const resolvedEndpoints = external
      ? [{ id: newEndpointID(), generation: '1', address: address.trim(), selectable: true }]
      : endpoints.map((item) => ({ ...item, address: item.address.trim() })).filter((item) => item.address)
    if (!external && !upstreamModel.trim()) {
      setError(copy("upstreamModel is required for self-hosted presets."))
      return
    }
    const specInput = {
      namespace,
      name,
      address,
      ...(upstreamModel.trim() ? { upstreamModel: upstreamModel.trim() } : {}),
      ...(credentialRef ? { credentialRef } : {}),
      ...(!external ? { endpoints: resolvedEndpoints, metricsCollectors: metrics, l2Pipeline } : {}),
    }
    const resource = buildPresetResource(preset, specInput)
    if (resource.kind !== 'pool') return
    const invalid = validateBackendPoolSpec(resource.spec as BackendPoolSpec)[0]
    if (invalid) {
      setError(`${invalid.field}: ${invalid.message}`)
      return
    }
    setBusy(true)
    try {
      await onCreate(resource)
    } catch (err) {
      setError(err instanceof Error ? err.message : copy("Could not save the pool draft."))
    } finally {
      setBusy(false)
    }
  }

  return (
    <EditorDialog
      open
      wide
      busy={busy}
      title={step === 'edit' ? copy("New backend pool") : copy("Provider presets")}
      subtitle={step === 'edit' && preset
        ? copy('{0} · prefilled standard BackendPoolSpec draft; nothing is live until you publish.', known(preset.label)!)
        : copy("Choose an external API provider or a self-hosted engine to open a prefilled pool editor.")}
      step={step === 'edit' && preset ? copy('Preset · {0}', known(preset.label)!) : copy("Step 1 of 2 · choose a preset")}
      onBack={step === 'edit' ? () => setStep('presets') : undefined}
      backLabel={copy("← Reselect preset")}
      titleId="provider-preset-title"
      testId="provider-preset-dialog"
      onSubmit={step === 'edit' ? submit : undefined}
      primaryLabel={step === 'edit' ? copy("Save draft") : undefined}
      primaryDisabled={step === 'edit' && (!name.trim() || (external ? !address.trim() : !upstreamModel.trim()))}
      secondaryLabel={copy("Cancel")}
      footerNote={step === 'edit'
        ? copy("Saving writes a standard BackendPoolSpec draft. Go to Releases to preview and publish.")
        : copy("Pick a provider to open the prefilled pool editor.")}
      onClose={onClose}
    >
      {step === 'presets' ? (
        <div className="stack gap-4" data-testid="provider-preset-list">
          {(['external', 'self_hosted'] as const).map((group) => (
            <section key={group} className="stack gap-2">
              <h3 className="text-sm font-semibold">{group === 'external' ? copy("External API providers") : copy("Self-hosted engines")}</h3>
              <div className="grid gap-2 sm:grid-cols-2">
                {providerPresets.filter((item) => item.group === group).map((item) => (
                  <button
                    key={item.id}
                    type="button"
                    className="choice-card stack gap-1 text-left"
                    data-testid={`provider-preset-${item.id}`}
                    onClick={() => applyPreset(item)}
                  >
                    <span className="font-semibold">{known(item.label)}</span>
                    <span className="muted text-xs">{known(item.description)}</span>
                  </button>
                ))}
              </div>
            </section>
          ))}
        </div>
      ) : preset ? (
        <fieldset className="stack gap-4" disabled={busy} data-testid="provider-preset-form">
          <div className="grid-2">
            <label>
              {copy("Namespace")}
              <select value={namespace} onChange={(event) => { setNamespace(event.target.value); setCredentialRef('') }}>
                {namespaces.map((item) => <option key={item} value={item}>{item}</option>)}
              </select>
            </label>
            <label>
              {copy("Name")}
              <input value={name} onChange={(event) => setName(event.target.value)} data-testid="field-preset-name" required />
            </label>
          </div>
          <p className="hint" data-testid="preset-auth-hint">{known(preset.authHint)}</p>
          {external ? (
            <>
              <label>
                {copy("Upstream base URL")}
                <input type="url" value={address} onChange={(event) => setAddress(event.target.value)} placeholder="https://api.example.test" data-testid="field-preset-endpoint" required />
              </label>
              <NameSelect
                label={copy("Credential name")}
                values={withCurrent(credentials, [credentialRef])}
                value={credentialRef}
                allowEmpty
                emptyLabel={copy("No upstream authentication")}
                testId="field-preset-credential"
                hint={copy("Same namespace only; the secret itself is never shown here.")}
                onChange={setCredentialRef}
              />
              <p className="muted text-xs">{copy("External pools skip L2. Probe and Sync Models are available from the pool row actions after saving.")}</p>
            </>
          ) : (
            <>
              <label>
                {copy("Upstream model")}
                <input value={upstreamModel} onChange={(event) => setUpstreamModel(event.target.value)} data-testid="field-preset-upstream-model" required />
              </label>
              <div className="stack gap-2">
                <p className="font-medium text-sm">{copy("Replica endpoints")}</p>
                {endpoints.map((endpoint, index) => (
                  <div key={index} className="stack gap-2 rounded-lg border border-slate-200 p-3">
                    <div className="flex items-end gap-2">
                      <label className="min-w-0 flex-1">
                        {copy("Endpoint URL")}
                        <input value={endpoint.address} placeholder="http://127.0.0.1:8000" data-testid={`field-preset-endpoint-${index}`} onChange={(event) => updateEndpoint(index, { address: event.target.value })} />
                      </label>
                      {endpoints.length > 1 ? (
                        <button type="button" className="btn" onClick={() => setEndpoints((prev) => prev.filter((_, at) => at !== index))}>{copy("Remove")}</button>
                      ) : null}
                    </div>
                    <div className="grid gap-2 sm:grid-cols-2">
                      <label>
                        {copy("Endpoint ID")}
                        <input value={endpoint.id} onChange={(event) => updateEndpoint(index, { id: event.target.value })} />
                      </label>
                      <label className="choice">
                        <input type="checkbox" checked={endpoint.selectable} onChange={(event) => updateEndpoint(index, { selectable: event.target.checked })} />
                        <span>{copy("Selectable")}</span>
                      </label>
                    </div>
                  </div>
                ))}
                <button type="button" className="btn" data-testid="add-preset-endpoint" onClick={() => setEndpoints((prev) => [...prev, { id: newEndpointID(prev), generation: '1', address: '', selectable: true }])}>{copy("Add endpoint")}</button>
              </div>
              <NameSelect
                label={copy("Credential name")}
                values={withCurrent(credentials, [credentialRef])}
                value={credentialRef}
                allowEmpty
                emptyLabel={copy("No upstream authentication")}
                onChange={setCredentialRef}
              />
              <PluginMountSelector
                label={copy("Metrics collectors")}
                catalog={builtinPlugins}
                category="metrics"
                stages={[METRICS_STAGE]}
                mounts={metrics}
                onChange={setMetrics}
                description={copy("Only publishable metrics_collector / CollectSignals plugins from the Admin catalog.")}
                testId="preset-metrics-collectors"
              />
              <L2StageEditor pipeline={l2Pipeline} builtinPlugins={builtinPlugins} onChange={setL2Pipeline} />
            </>
          )}
          {error ? <p className="error" role="alert">{error}</p> : null}
        </fieldset>
      ) : null}
    </EditorDialog>
  )
}
