import { useMemo, useState, type FormEvent, type ReactNode } from 'react'
import { ChevronRight, Zap } from 'lucide-react'
import { AdminAPIError, type AdminClient } from '../../api/client'
import type {
  BuiltinPluginInfo, Endpoint, ListedResource, ProbeUpstreamResponse,
} from '../../api/types'
import { knownNamespaces, namesInNamespace } from '../../lib/catalog'
import { newEndpointID, type NewResource } from '../../lib/createResource'
import { pluginKey, mountActive, type L2StageName } from '../../lib/pluginSchema'
import { providerPresetById, providerPresets } from '../../lib/providerPresets'
import { validateBackendPoolSpec, validateEndpointAddress } from '../../lib/validation'
import { EditorDialog } from '../EditorDialog'
import { NameSelect } from '../NameSelect'
import {
  L2_STAGES, buildRecommendedMounts, buildWizardDrafts, describeProbe, l2Options,
  metricsOptions, pluginRecommendations, type WizardPath, type WizardSelectedPlugins,
} from './drafts'

type WizardStep =
  | 'path'
  | 'external-setup'
  | 'external-probe'
  | 'external-confirm'
  | 'self-setup'
  | 'self-plugins'
  | 'self-confirm'
  | 'done'

type CredentialMode = 'skip' | 'existing' | 'new'

const NEW_ENTRY = '__new_entry__'
const DRAFTS_WRITTEN = '已写入草稿，请前往 Releases 预览并发布'

export interface QuickSetupWizardProps {
  resources: ListedResource[]
  groups: string[]
  builtinPlugins?: BuiltinPluginInfo[]
  client: AdminClient
  /** Host createResource/onCreate: standard PUT drafts, unpublishedEdits + inventory refresh. */
  onCreate: (resource: NewResource) => Promise<void>
  /** Explicitly mark the host's unpublished-draft flag for direct If-Match writes. */
  onUnpublished?: () => void
  /** Refresh inventory after the whole dependency-ordered batch. */
  onRefreshInventory?: () => Promise<void> | void
  onClose: () => void
  onGoPublish: () => void
}

interface ProbeState {
  loading?: boolean
  result?: ProbeUpstreamResponse
  error?: string
}

/**
 * One EditorDialog with sub-steps for both high-frequency onboarding paths.
 * Nothing is published here: the wizard only writes standard drafts and
 * hands the operator off to Releases for Preview → Publish.
 */
export function QuickSetupWizard({
  resources, groups, builtinPlugins, client, onCreate, onUnpublished,
  onRefreshInventory, onClose, onGoPublish,
}: QuickSetupWizardProps) {
  const [step, setStep] = useState<WizardStep>('path')
  const [path, setPath] = useState<WizardPath | null>(null)
  const [presetId, setPresetId] = useState('')
  const [namespace, setNamespace] = useState('default')
  const [poolName, setPoolName] = useState('')
  const [baseUrl, setBaseUrl] = useState('')
  const [upstreamModel, setUpstreamModel] = useState('')
  const [endpoints, setEndpoints] = useState<Endpoint[]>([])
  const [credentialMode, setCredentialMode] = useState<CredentialMode>('skip')
  const [credentialRef, setCredentialRef] = useState('')
  const [credentialName, setCredentialName] = useState('upstream-key')
  const [material, setMaterial] = useState('')
  const [selectedPlugins, setSelectedPlugins] = useState<WizardSelectedPlugins>(
    () => pluginRecommendations(builtinPlugins).recommended,
  )
  const [probe, setProbe] = useState<ProbeState>({})
  const [selectedModels, setSelectedModels] = useState<Record<string, boolean>>({})
  const [modelMapping, setModelMapping] = useState<Record<string, string>>({})
  const [entryChoice, setEntryChoice] = useState(NEW_ENTRY)
  const [entryName, setEntryName] = useState('chat')
  const [modelName, setModelName] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [written, setWritten] = useState<string[]>([])

  const namespaces = useMemo(() => knownNamespaces(resources), [resources])
  const credentials = useMemo(() => namesInNamespace(resources, 'credential', namespace), [resources, namespace])
  const entries = useMemo(() => namesInNamespace(resources, 'entry', namespace), [resources, namespace])
  const recommendations = useMemo(() => pluginRecommendations(builtinPlugins), [builtinPlugins])
  const preset = providerPresetById(presetId)
  const releaseGroup = groups.find((group) => group === 'default') ?? groups[0] ?? 'default'
  const probeModels = probe.result?.ok ? (probe.result.models ?? []) : []
  const survey = probe.result ? describeProbe(probe.result) : undefined
  const probeCredentialRef = path === 'external'
    ? credentialMode === 'new' ? credentialName.trim() : credentialMode === 'existing' ? credentialRef : ''
    : ''
  const firstSubStep = step === 'external-setup' || step === 'self-setup'

  function isSegment(value: string): boolean {
    return value !== '.' && value !== '..' && /^[^\s/\\]+$/u.test(value)
  }

  function choosePath(next: WizardPath) {
    const first = providerPresets.find((item) => item.group === next)
    setPath(next)
    setPresetId(first?.id ?? '')
    setPoolName(first?.defaultName ?? '')
    setBaseUrl(first?.address ?? '')
    setUpstreamModel(first?.upstreamModel ?? '')
    setEndpoints(next === 'self_hosted'
      ? [{ id: newEndpointID(), generation: '1', address: first?.address ?? '', selectable: true }] : [])
    setCredentialMode('skip')
    setCredentialRef('')
    setCredentialName('upstream-key')
    setMaterial('')
    setSelectedPlugins(pluginRecommendations(builtinPlugins).recommended)
    setProbe({})
    setSelectedModels({})
    setModelMapping({})
    setModelName(next === 'self_hosted' ? (first?.upstreamModel ?? '') : '')
    setWritten([])
    setError(null)
    setStep(next === 'external' ? 'external-setup' : 'self-setup')
  }

  function applyPreset(id: string) {
    const next = providerPresetById(id)
    if (!next) return
    setPresetId(id)
    setPoolName(next.defaultName)
    if (next.group === 'external') setBaseUrl(next.address)
    else {
      setUpstreamModel(next.upstreamModel ?? '')
      setEndpoints([{ id: newEndpointID(), generation: '1', address: next.address, selectable: true }])
      setModelName(next.upstreamModel ?? '')
    }
    setError(null)
  }

  function updateEndpoint(index: number, patch: Partial<Endpoint>) {
    setEndpoints((prev) => prev.map((item, at) => at === index ? { ...item, ...patch } : item))
  }

  function toggleSelectedPlugin(kind: 'metrics' | 'l2', active: string, stage: L2StageName | '', enabled: boolean) {
    setSelectedPlugins((prev) => {
      if (kind === 'metrics') {
        return { ...prev, metrics: toggle(prev.metrics, active, enabled) }
      }
      const key = (stage || 'filter') as L2StageName
      return { ...prev, l2: { ...prev.l2, [key]: toggle(prev.l2[key] ?? [], active, enabled) } }
    })
  }

  async function runProbe() {
    if (probe.loading || busy) return
    setProbe({ loading: true })
    setError(null)
    try {
      const result = await client.probeUpstream(namespace, {
        kind: 'external',
        endpoint: baseUrl.trim(),
        ...(probeCredentialRef
          ? { credentialRef: probeCredentialRef, upstreamAuth: 'credential' }
          : { upstreamAuth: 'none' }),
        ...(preset?.probePath ? { probePath: preset.probePath } : {}),
      })
      setProbe({ result })
      if (result.ok) {
        const models = result.models ?? []
        setSelectedModels(Object.fromEntries(models.map((model) => [model, true])))
        setModelMapping(Object.fromEntries(models.map((model) => [model, model])))
      }
    } catch (err) {
      setProbe({ error: err instanceof Error ? err.message : 'Control-plane probe failed.' })
    }
  }

  function goConfirm() {
    setEntryChoice(entries.length ? entries[0] : NEW_ENTRY)
    if (!modelName.trim()) {
      setModelName(path === 'external' ? (probeModels[0] ?? 'chat-model') : (upstreamModel.trim() || 'my-model'))
    }
    setError(null)
    setStep(path === 'external' ? 'external-confirm' : 'self-confirm')
  }

  function validateSetup(): string | null {
    if (!isSegment(namespace) || !isSegment(poolName)) {
      return 'Namespace and pool name must not contain spaces or slashes, or be "." or "..".'
    }
    if (path === 'external') {
      const invalid = validateEndpointAddress(baseUrl.trim(), 'external')[0]
      if (invalid) return `${invalid.field}: ${invalid.message}`
      if (credentialMode === 'existing' && !credentialRef) return 'Select a credential in the same namespace.'
      if (credentialMode === 'new') {
        if (!isSegment(credentialName.trim())) return 'Enter a credential name without spaces or slashes.'
        if (!material) return 'Credential material is required for a new credential draft.'
      }
      return null
    }
    if (!upstreamModel.trim()) return 'upstreamModel is required for self-hosted replicas.'
    const resolved = endpoints.map((item) => ({ ...item, address: item.address.trim() })).filter((item) => item.address)
    if (!resolved.length) return 'Add at least one replica endpoint.'
    const invalid = validateBackendPoolSpec({ kind: 'self_hosted', staticEndpoints: resolved, l2Pipeline: {} })[0]
    return invalid ? `${invalid.field}: ${invalid.message}` : null
  }

  function confirmDrafts(): { drafts: NewResource[]; error?: string } {
    const entry = entryChoice === NEW_ENTRY ? entryName.trim() : entryChoice
    if (!isSegment(entry)) return { drafts: [], error: 'Select an entry or enter a new entry name.' }
    const model = modelName.trim()
    if (!isSegment(model)) return { drafts: [], error: 'Enter a public model name without spaces or slashes.' }
    const synced = path === 'external'
      ? probeModels.filter((modelId) => selectedModels[modelId])
        .map((modelId) => ({ upstream: modelId, publicName: (modelMapping[modelId] ?? modelId).trim() || modelId }))
      : []
    if (synced.some((item) => !isSegment(item.publicName))) {
      return { drafts: [], error: 'Public model names must not contain spaces or slashes.' }
    }
    if (!preset) return { drafts: [], error: 'Choose a provider preset.' }
    const mounts = buildRecommendedMounts(builtinPlugins, selectedPlugins)
    const credential = path === 'external' && credentialMode === 'new'
      ? { name: credentialName.trim(), material }
      : undefined
    return {
      drafts: buildWizardDrafts({
        path: path ?? 'external',
        preset,
        namespace,
        poolName,
        ...(path === 'external'
          ? { baseUrl: baseUrl.trim() }
          : {
            upstreamModel: upstreamModel.trim(),
            endpoints: endpoints
              .map((item) => ({ ...item, address: item.address.trim() }))
              .filter((item) => item.address),
          }),
        ...(credential ? { credential } : {}),
        ...(credentialMode === 'existing' && path === 'external' ? { credentialRef } : {}),
        metricsCollectors: mounts.metricsCollectors,
        l2Pipeline: mounts.l2Pipeline,
        entry: { name: entry, create: entryChoice === NEW_ENTRY, releaseGroup },
        modelName: model,
        syncedModels: synced,
      }),
    }
  }

  /** Existing routes are updated with PUT + If-Match; new ones go through onCreate. */
  async function writeDraft(draft: NewResource) {
    if (draft.kind === 'route') {
      const listed = resources.find((item) => item.kind === 'route' &&
        item.meta.namespace === draft.namespace && item.meta.name === draft.name &&
        item.summary.includes(`entry=${draft.entryId}`))
      if (listed) {
        let spec = draft.spec
        let ifMatch = listed.meta.revision
        try {
          const existing = await client.getRoute(draft.namespace, draft.entryId, draft.name)
          ifMatch = existing.meta.revision
          spec = { ...existing.spec, model: draft.spec.model, targets: draft.spec.targets }
        } catch (err) {
          if (!(err instanceof AdminAPIError) || err.status !== 404) throw err
          ifMatch = ''
        }
        await client.putRoute(draft.namespace, draft.entryId, draft.name, spec, ifMatch)
        onUnpublished?.()
        return
      }
    }
    await onCreate(draft)
  }

  async function writeDrafts(drafts: NewResource[]) {
    if (busy) return
    setBusy(true)
    setError(null)
    const labels: string[] = []
    try {
      for (const draft of drafts) {
        await writeDraft(draft)
        labels.push(`${draft.kind} ${draft.namespace}/${draft.name}`)
        setWritten([...labels])
      }
      // Write-only material lives in component state only and is dropped after use.
      setMaterial('')
      setCredentialMode('skip')
      onUnpublished?.()
      await onRefreshInventory?.()
      setStep('done')
    } catch (err) {
      if (labels.length) {
        setMaterial('')
        setError(`Drafts written: ${labels.join(', ')}. Setup stopped. Review the drafts before retrying.`)
      } else if (err instanceof AdminAPIError && err.status === 412) {
        setError('A resource with that name already exists. Choose a different name.')
      } else {
        setError(err instanceof Error ? err.message : 'Could not write the drafts.')
      }
    } finally {
      setBusy(false)
    }
  }

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (busy) return
    const setupError = step === 'external-setup' || step === 'self-setup' ? validateSetup() : null
    if (setupError) { setError(setupError); return }
    if (step === 'external-setup') { setError(null); setStep('external-probe'); return }
    if (step === 'external-probe' || step === 'self-plugins') { goConfirm(); return }
    if (step === 'self-setup') {
      setError(null)
      setSelectedPlugins(recommendations.recommended)
      setStep('self-plugins')
      return
    }
    if (step === 'external-confirm' || step === 'self-confirm') {
      const result = confirmDrafts()
      if (result.error) { setError(result.error); return }
      setError(null)
      void writeDrafts(result.drafts)
    }
  }

  function back() {
    if (busy) return
    setError(null)
    switch (step) {
      case 'external-setup':
      case 'self-setup':
        setStep('path')
        break
      case 'external-probe': setStep('external-setup'); break
      case 'external-confirm': setStep('external-probe'); break
      case 'self-plugins': setStep('self-setup'); break
      case 'self-confirm': setStep('self-plugins'); break
      default: break
    }
  }

  let body: ReactNode
  let stepLabel: string
  let primaryLabel: string | undefined
  let footerNote: ReactNode
  let footerExtra: ReactNode
  let title = 'Quick Setup Wizard'
  let subtitle = '快速接入向导 · 从空配置到首次发布，只写草稿，不绕过 Preview → Publish。'

  if (step === 'path') {
    stepLabel = 'Step 1 · choose a path / 选择接入路线'
    footerNote = 'Both paths write standard drafts in dependency order; publish happens only in Releases.'
    primaryLabel = undefined
    body = (
      <div className="stack gap-4" data-testid="wizard-path-list">
        <p className="hint">
          Credential (optional) → BackendPool → Entry → ModelRoute → Publish. Sub-steps stay inside this dialog.
        </p>
        <div className="grid gap-3 sm:grid-cols-2">
          <PathCard
            testId="wizard-path-external"
            title="接入外部 API 厂商 / External API"
            description="Base URL, optional same-namespace credential, control-plane probe and upstream model sync."
            presets={providerPresets.filter((item) => item.group === 'external').map((item) => item.label)}
            onClick={() => choosePath('external')}
          />
          <PathCard
            testId="wizard-path-self_hosted"
            title="接入本地自托管 / Self-hosted"
            description="upstreamModel, replica endpoints, publishable L2 / Metrics recommendations."
            presets={providerPresets.filter((item) => item.group === 'self_hosted').map((item) => item.label)}
            onClick={() => choosePath('self_hosted')}
          />
        </div>
      </div>
    )
  } else if (step === 'external-setup') {
    stepLabel = 'External API · Step 2 of 4 · upstream & credential'
    primaryLabel = 'Continue'
    footerNote = 'The credential value is write-only: kept in memory, never stored or echoed.'
    body = (
      <fieldset className="stack gap-4" disabled={busy} data-testid="wizard-form">
        <div className="grid-2">
          <label>
            Namespace
            <select value={namespace} data-testid="wizard-namespace" onChange={(event) => {
              setNamespace(event.target.value)
              setCredentialRef('')
            }}>
              {namespaces.map((item) => <option key={item} value={item}>{item}</option>)}
            </select>
          </label>
          <label>
            Provider preset
            <select value={presetId} data-testid="wizard-preset" onChange={(event) => applyPreset(event.target.value)}>
              {providerPresets.filter((item) => item.group === 'external').map((item) => (
                <option key={item.id} value={item.id}>{item.label}</option>
              ))}
            </select>
          </label>
          <label>
            Pool name
            <input value={poolName} data-testid="wizard-pool-name" onChange={(event) => setPoolName(event.target.value)} />
          </label>
          <label>
            Upstream base URL
            <input type="url" value={baseUrl} data-testid="wizard-base-url" placeholder="https://api.example.test/v1" onChange={(event) => setBaseUrl(event.target.value)} />
          </label>
        </div>
        <p className="hint">{preset?.authHint}</p>
        <label>
          Credential draft
          <select value={credentialMode} data-testid="wizard-credential-mode" onChange={(event) => setCredentialMode(event.target.value as CredentialMode)}>
            <option value="skip">Skip credential (no upstream authentication)</option>
            <option value="existing">Select an existing credential in this namespace</option>
            <option value="new">Write a new credential draft</option>
          </select>
        </label>
        {credentialMode === 'existing' ? (
          <NameSelect
            label="Credential name"
            values={credentials}
            value={credentialRef}
            allowEmpty
            emptyLabel={credentials.length ? 'Select a credential' : 'No credential in this namespace'}
            testId="wizard-credential-select"
            hint="Same namespace only; stored material is never shown."
            onChange={setCredentialRef}
          />
        ) : null}
        {credentialMode === 'new' ? (
          <div className="grid-2">
            <label>
              Credential name
              <input value={credentialName} data-testid="wizard-credential-name" onChange={(event) => setCredentialName(event.target.value)} />
            </label>
            <label>
              Credential material (write-only)
              <input
                type="password"
                value={material}
                data-testid="wizard-credential-material"
                autoComplete="off"
                spellCheck={false}
                onChange={(event) => setMaterial(event.target.value)}
              />
            </label>
          </div>
        ) : null}
        <p className="muted text-xs">External API pools skip L2. Probe and model sync are optional sub-steps.</p>
        {error ? <p className="error" role="alert" data-testid="wizard-error">{error}</p> : null}
      </fieldset>
    )
  } else if (step === 'external-probe') {
    stepLabel = 'External API · Step 3 of 4 · control-plane probe (optional)'
    primaryLabel = 'Continue'
    footerNote = survey ? survey.summary : 'Probe is optional. Skipping it still writes standard drafts.'
    footerExtra = (
      <button type="button" className="btn" data-testid="wizard-run-probe" disabled={busy || probe.loading} onClick={() => void runProbe()}>
        <Zap size={14} aria-hidden="true" /> Probe upstream
      </button>
    )
    body = (
      <fieldset className="stack gap-4" disabled={busy} data-testid="wizard-form">
        <p className="hint">
          Calls <code>client.probeUpstream</code> through the control plane. A successful probe does not prove
          data-plane reachability; failure may mean the control plane could not reach the target.
        </p>
        <p className="muted text-xs">{namespace}/{poolName} · {baseUrl} · probePath {preset?.probePath ?? '/v1/models'}</p>
        {probe.loading ? <p className="muted" role="status">Probing…</p> : null}
        {survey ? (
          <p className={survey.ok ? 'ok wrap-anywhere' : 'error wrap-anywhere'} role="status" data-testid="wizard-probe-result">
            {survey.summary}
          </p>
        ) : null}
        {survey?.controlPlaneUnreachable ? (
          <p className="error" data-testid="wizard-probe-cp-unreachable">
            Control-plane network unreachable · 控制面网络不可达. This is a control-plane network failure,
            not a channel/provider fault.
          </p>
        ) : null}
        {!survey?.ok && survey ? (
          <p className="warn" data-testid="wizard-probe-failed">
            Upstream probe failed{probe.result?.errorCode ? ` · ${probe.result.errorCode}` : ''}. Drafts can still be written.
          </p>
        ) : null}
        {probe.error ? <p className="error" role="alert" data-testid="wizard-error">{probe.error}</p> : null}
        {probeModels.length ? (
          <p className="muted text-xs" data-testid="wizard-probe-models">
            {probeModels.length} upstream model(s) available for sync: {probeModels.join(', ')}
          </p>
        ) : null}
        {error ? <p className="error" role="alert" data-testid="wizard-error">{error}</p> : null}
      </fieldset>
    )
  } else if (step === 'self-setup') {
    stepLabel = 'Self-hosted · Step 2 of 4 · upstream model & replicas'
    primaryLabel = 'Continue'
    footerNote = 'Replica addresses are not public model names; those are declared in ModelRoute.'
    body = (
      <fieldset className="stack gap-4" disabled={busy} data-testid="wizard-form">
        <div className="grid-2">
          <label>
            Namespace
            <select value={namespace} data-testid="wizard-namespace" onChange={(event) => setNamespace(event.target.value)}>
              {namespaces.map((item) => <option key={item} value={item}>{item}</option>)}
            </select>
          </label>
          <label>
            Provider preset
            <select value={presetId} data-testid="wizard-preset" onChange={(event) => applyPreset(event.target.value)}>
              {providerPresets.filter((item) => item.group === 'self_hosted').map((item) => (
                <option key={item.id} value={item.id}>{item.label}</option>
              ))}
            </select>
          </label>
          <label>
            Pool name
            <input value={poolName} data-testid="wizard-pool-name" onChange={(event) => setPoolName(event.target.value)} />
          </label>
          <label>
            upstreamModel
            <input value={upstreamModel} data-testid="wizard-upstream-model" onChange={(event) => setUpstreamModel(event.target.value)} />
          </label>
        </div>
        <div className="stack gap-2">
          <p className="text-sm font-medium">Replica endpoints</p>
          {endpoints.map((endpoint, index) => (
            <div key={index} className="stack gap-2 rounded-lg border border-slate-200 p-3" data-testid={`wizard-endpoint-${index}`}>
              <div className="grid-2">
                <label>
                  Endpoint ID
                  <input value={endpoint.id} data-testid={`wizard-endpoint-id-${index}`} onChange={(event) => updateEndpoint(index, { id: event.target.value })} />
                </label>
                <label className="choice self-end">
                  <input
                    type="checkbox"
                    checked={endpoint.selectable}
                    data-testid={`wizard-endpoint-selectable-${index}`}
                    onChange={(event) => updateEndpoint(index, { selectable: event.target.checked })}
                  />
                  <span>selectable</span>
                </label>
              </div>
              <div className="flex items-end gap-2">
                <label className="min-w-0 flex-1">
                  Address
                  <input value={endpoint.address} data-testid={`wizard-endpoint-address-${index}`} placeholder="http://127.0.0.1:8000" onChange={(event) => updateEndpoint(index, { address: event.target.value })} />
                </label>
                {endpoints.length > 1 ? (
                  <button type="button" className="btn" onClick={() => setEndpoints((prev) => prev.filter((_, at) => at !== index))}>Remove</button>
                ) : null}
              </div>
            </div>
          ))}
          <button
            type="button"
            className="btn"
            data-testid="wizard-add-endpoint"
            onClick={() => setEndpoints((prev) => [...prev, { id: newEndpointID(prev), generation: '1', address: '', selectable: true }])}
          >
            Add endpoint
          </button>
        </div>
        {error ? <p className="error" role="alert" data-testid="wizard-error">{error}</p> : null}
      </fieldset>
    )
  } else if (step === 'self-plugins') {
    stepLabel = 'Self-hosted · Step 3 of 4 · publishable L2 / Metrics'
    primaryLabel = 'Continue'
    footerNote = 'Only publishable === true plugins with matching category and stages can be mounted.'
    body = (
      <fieldset className="stack gap-4" disabled={busy} data-testid="wizard-form">
        <fieldset className="choice-card" data-testid="wizard-metrics-collectors">
          <legend>Metrics collectors (CollectSignals)</legend>
          {metricsOptions(builtinPlugins).length ? null : <p className="hint">No publishable metrics collector in the current Admin catalog.</p>}
          {metricsOptions(builtinPlugins).map((plugin) => (
            <label key={pluginKey(plugin)} className="choice">
              <input
                type="checkbox"
                checked={selectedPlugins.metrics.includes(mountActive(plugin))}
                data-testid={`wizard-metrics-${mountActive(plugin)}`}
                onChange={(event) => toggleSelectedPlugin('metrics', mountActive(plugin), '', event.target.checked)}
              />
              <span><code>{mountActive(plugin)}</code> <span className="muted">· Publishable</span></span>
            </label>
          ))}
        </fieldset>
        {L2_STAGES.map((stage) => (
          <fieldset key={stage} className="choice-card" data-testid={`wizard-l2-${stage}`}>
            <legend>L2 {stage} ({stageOptionsLabel(stage)})</legend>
            {l2Options(builtinPlugins, stage).length ? null : <p className="hint">No publishable {stage} plugin in the current Admin catalog.</p>}
            {l2Options(builtinPlugins, stage).map((plugin) => (
              <label key={pluginKey(plugin)} className="choice">
                <input
                  type="checkbox"
                  checked={(selectedPlugins.l2[stage] ?? []).includes(mountActive(plugin))}
                  data-testid={`wizard-l2-${stage}-${mountActive(plugin)}`}
                  onChange={(event) => toggleSelectedPlugin('l2', mountActive(plugin), stage, event.target.checked)}
                />
                <span><code>{mountActive(plugin)}</code> <span className="muted">· Publishable · {plugin.stages?.join(', ')}</span></span>
              </label>
            ))}
          </fieldset>
        ))}
        <p className="hint" data-testid="wizard-registered-only">
          Registered-only plugins stay read-only and cannot be mounted
          {recommendations.registeredOnly.length ? `: ${recommendations.registeredOnly.join(', ')}` : '.'}
        </p>
        {error ? <p className="error" role="alert" data-testid="wizard-error">{error}</p> : null}
      </fieldset>
    )
  } else if (step === 'external-confirm' || step === 'self-confirm') {
    stepLabel = `${path === 'external' ? 'External API' : 'Self-hosted'} · Step 4 of 4 · entry & public model`
    primaryLabel = 'Write drafts'
    footerNote = 'Credential (optional) → BackendPool → Entry → ModelRoute. Drafts are not live until published.'
    body = (
      <fieldset className="stack gap-4" disabled={busy} data-testid="wizard-form">
        <div className="grid-2">
          <label>
            Owning Entry
            <select value={entryChoice} data-testid="wizard-entry-select" onChange={(event) => setEntryChoice(event.target.value)}>
              {entries.map((item) => <option key={item} value={item}>{item} (existing)</option>)}
              <option value={NEW_ENTRY}>Create a new entry draft</option>
            </select>
          </label>
          {entryChoice === NEW_ENTRY ? (
            <label>
              New entry name
              <input value={entryName} data-testid="wizard-entry-name" onChange={(event) => setEntryName(event.target.value)} />
            </label>
          ) : null}
          <label>
            Public model name
            <input value={modelName} data-testid="wizard-model-name" onChange={(event) => setModelName(event.target.value)} />
          </label>
        </div>
        {path === 'external' ? (
          <div className="stack gap-2">
            <p className="text-sm font-medium">Sync models from the probe (optional)</p>
            {probeModels.length ? (
              <div className="overflow-x-auto rounded-lg border border-slate-200">
                <table className="data-table" data-testid="wizard-model-mapping">
                  <thead>
                    <tr><th scope="col">Select</th><th scope="col">Upstream model</th><th scope="col">Public model name</th></tr>
                  </thead>
                  <tbody>
                    {probeModels.map((model, index) => (
                      <tr key={model}>
                        <td>
                          <input
                            type="checkbox"
                            checked={Boolean(selectedModels[model])}
                            aria-label={`Select ${model}`}
                            data-testid={`wizard-sync-model-${index}`}
                            onChange={(event) => setSelectedModels((prev) => ({ ...prev, [model]: event.target.checked }))}
                          />
                        </td>
                        <td><code className="wrap-anywhere">{model}</code></td>
                        <td>
                          <input
                            value={modelMapping[model] ?? model}
                            aria-label={`Public name for ${model}`}
                            data-testid={`wizard-sync-name-${index}`}
                            onChange={(event) => setModelMapping((prev) => ({ ...prev, [model]: event.target.value }))}
                          />
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            ) : (
              <p className="hint" data-testid="wizard-no-models">No measured upstream models to sync. Only the public model route is written.</p>
            )}
          </div>
        ) : (
          <p className="hint" data-testid="wizard-self-no-sync">Self-hosted pools do not support Sync Models; replicas are not public model names.</p>
        )}
        {error ? <p className="error" role="alert" data-testid="wizard-error">{error}</p> : null}
      </fieldset>
    )
  } else {
    stepLabel = 'Drafts written · Preview → Publish in Releases'
    title = 'Quick Setup Wizard · drafts written'
    subtitle = `${namespace}/${poolName} · ${written.length} standard draft declaration(s).`
    footerNote = 'Preview locks the selection before Publish; nothing here bypasses the release pipeline.'
    footerExtra = (
      <button
        type="button"
        className="btn btn-primary"
        data-testid="wizard-go-publish"
        onClick={() => { onClose(); onGoPublish() }}
      >
        Go to Releases · Go to Publish <ChevronRight size={15} aria-hidden="true" />
      </button>
    )
    body = (
      <div className="stack gap-4" data-testid="wizard-done">
        <p className="ok" role="status" data-testid="wizard-drafts-written">
          {DRAFTS_WRITTEN}。Drafts written. Go to Releases to preview and publish; nothing is live yet.
        </p>
        <ul className="muted text-sm" data-testid="wizard-written-drafts">
          {written.map((label, index) => <li key={`${label}-${index}`}>{index + 1}. {label} (draft)</li>)}
        </ul>
      </div>
    )
  }

  if (step !== 'path' && step !== 'done') {
    footerExtra = (
      <>
        <button
          type="button"
          className="btn"
          data-testid="wizard-reselect-path"
          disabled={busy || probe.loading}
          onClick={() => { setError(null); setStep('path') }}
        >
          ← 重选路线 · Reselect path
        </button>
        {footerExtra}
      </>
    )
  }

  return (
    <EditorDialog
      open
      wide
      busy={busy || probe.loading}
      title={title}
      subtitle={subtitle}
      titleId="quick-setup-wizard-title"
      testId="quick-setup-wizard"
      step={stepLabel}
      onBack={step !== 'path' && step !== 'done' ? back : undefined}
      backLabel={firstSubStep ? '← 重选路线 · Reselect path' : '← 上一步 · Back'}
      onSubmit={primaryLabel ? submit : undefined}
      primaryLabel={primaryLabel}
      primaryDisabled={busy || probe.loading}
      secondaryLabel="Cancel"
      footerNote={footerNote}
      footerExtra={footerExtra}
      onClose={onClose}
    >
      <div data-testid="policy-wizard">{body}</div>
    </EditorDialog>
  )
}

function PathCard({ testId, title, description, presets, onClick }: {
  testId: string
  title: string
  description: string
  presets: string[]
  onClick: () => void
}) {
  return (
    <button type="button" className="choice-card stack gap-2 text-left" data-testid={testId} onClick={onClick}>
      <span className="font-semibold text-slate-950">{title}</span>
      <span className="muted text-xs">{description}</span>
      <span className="muted text-[11px]">Presets: {presets.join(' · ')}</span>
    </button>
  )
}

function stageOptionsLabel(stage: L2StageName): string {
  return stage === 'filter' ? 'Filter' : stage === 'score' ? 'Score' : 'Pick'
}

function toggle(values: string[], active: string, enabled: boolean): string[] {
  const rest = values.filter((item) => item !== active)
  return enabled ? [...rest, active] : rest
}
