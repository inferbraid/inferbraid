import { useI18n } from '../../i18n'
import { setupCopy } from '../../i18n/setup'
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
  const copy = setupCopy[useI18n().locale]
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
  const survey = probe.result ? describeProbe(probe.result, copy) : undefined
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
      setProbe({ error: err instanceof Error ? err.message : copy.controlPlaneProbeFailed })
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
      return copy.namespaceAndPoolNameMustNot
    }
    if (path === 'external') {
      const invalid = validateEndpointAddress(baseUrl.trim(), 'external')[0]
      if (invalid) return copy.endpointHint
      if (credentialMode === 'existing' && !credentialRef) return copy.selectACredentialInTheSame
      if (credentialMode === 'new') {
        if (!isSegment(credentialName.trim())) return copy.enterACredentialNameWithoutSpaces
        if (!material) return copy.credentialMaterialIsRequiredForA
      }
      return null
    }
    if (!upstreamModel.trim()) return 'upstreamModel is required for self-hosted replicas.'
    const resolved = endpoints.map((item) => ({ ...item, address: item.address.trim() })).filter((item) => item.address)
    if (!resolved.length) return copy.addAtLeastOneReplicaEndpoint
    const invalid = validateBackendPoolSpec({ kind: 'self_hosted', staticEndpoints: resolved, l2Pipeline: {} })[0]
    if (!invalid) return null
    return `${invalid.field}: ${invalid.field.endsWith('.id') ? copy.idHint : copy.replicaHint}`
  }

  function confirmDrafts(): { drafts: NewResource[]; error?: string } {
    const entry = entryChoice === NEW_ENTRY ? entryName.trim() : entryChoice
    if (!isSegment(entry)) return { drafts: [], error: copy.selectAnEntryOrEnterA }
    const model = modelName.trim()
    if (!isSegment(model)) return { drafts: [], error: copy.enterAPublicModelNameWithout }
    const synced = path === 'external'
      ? probeModels.filter((modelId) => selectedModels[modelId])
        .map((modelId) => ({ upstream: modelId, publicName: (modelMapping[modelId] ?? modelId).trim() || modelId }))
      : []
    if (synced.some((item) => !isSegment(item.publicName))) {
      return { drafts: [], error: copy.publicModelNamesMustNotContain }
    }
    if (!preset) return { drafts: [], error: copy.chooseAProviderPreset }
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
        setError(`${copy.partial}: ${labels.join(', ')}. ${copy.stop}`)
      } else if (err instanceof AdminAPIError && err.status === 412) {
        setError(copy.aResourceWithThatNameAlready)
      } else {
        setError(err instanceof Error ? err.message : copy.couldNotWriteTheDrafts)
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
  let title = copy.quickSetupWizard
  let subtitle = copy.configureTheUpstreamAndRouteThen

  if (step === 'path') {
    stepLabel = copy.step1Of4ChooseA
    footerNote = copy.bothPathsWriteStandardDraftsIn
    primaryLabel = undefined
    body = (
      <div className="stack gap-4" data-testid="wizard-path-list">
        <p className="hint">
          {copy.credentialOptionalBackendpoolEntryModelroutePublish}
        </p>
        <div className="grid gap-3 sm:grid-cols-2">
          <PathCard
            testId="wizard-path-external"
            title={copy.externalApi}
            description={copy.baseUrlOptionalSameNamespaceCredential}
            presets={providerPresets.filter((item) => item.group === 'external').map((item) => item.label)}
            onClick={() => choosePath('external')}
          />
          <PathCard
            testId="wizard-path-self_hosted"
            title={copy.selfHosted}
            description={copy.upstreammodelReplicaEndpointsPublishableL2Metrics}
            presets={providerPresets.filter((item) => item.group === 'self_hosted').map((item) => item.label)}
            onClick={() => choosePath('self_hosted')}
          />
        </div>
      </div>
    )
  } else if (step === 'external-setup') {
    stepLabel = copy.externalApiStep2Of4
    primaryLabel = copy.continue
    footerNote = copy.theCredentialValueIsWriteOnly
    body = (
      <fieldset className="stack gap-4" disabled={busy} data-testid="wizard-form">
        <div className="grid-2">
          <label>
            {copy.namespace}
            <select value={namespace} data-testid="wizard-namespace" onChange={(event) => {
              setNamespace(event.target.value)
              setCredentialRef('')
            }}>
              {namespaces.map((item) => <option key={item} value={item}>{item}</option>)}
            </select>
          </label>
          <label>
            {copy.providerPreset}
            <select value={presetId} data-testid="wizard-preset" onChange={(event) => applyPreset(event.target.value)}>
              {providerPresets.filter((item) => item.group === 'external').map((item) => (
                <option key={item.id} value={item.id}>{item.label}</option>
              ))}
            </select>
          </label>
          <label>
            {copy.poolName}
            <input value={poolName} data-testid="wizard-pool-name" onChange={(event) => setPoolName(event.target.value)} />
          </label>
          <label>
            {copy.upstreamBaseUrl}
            <input type="url" value={baseUrl} data-testid="wizard-base-url" placeholder="https://api.example.test/v1" onChange={(event) => setBaseUrl(event.target.value)} />
          </label>
        </div>
        <p className="hint">{preset?.authHint}</p>
        <label>
          {copy.credentialDraft}
          <select value={credentialMode} data-testid="wizard-credential-mode" onChange={(event) => setCredentialMode(event.target.value as CredentialMode)}>
            <option value="skip">{copy.skipCredentialNoUpstreamAuthentication}</option>
            <option value="existing">{copy.selectAnExistingCredentialInThis}</option>
            <option value="new">{copy.writeANewCredentialDraft}</option>
          </select>
        </label>
        {credentialMode === 'existing' ? (
          <NameSelect
            label={copy.credentialName}
            values={credentials}
            value={credentialRef}
            allowEmpty
            emptyLabel={credentials.length ? copy.selectACredential : copy.noCredentialInThisNamespace}
            testId="wizard-credential-select"
            hint={copy.sameNamespaceOnlyStoredMaterialIs}
            onChange={setCredentialRef}
          />
        ) : null}
        {credentialMode === 'new' ? (
          <div className="grid-2">
            <label>
              {copy.credentialName}
              <input value={credentialName} data-testid="wizard-credential-name" onChange={(event) => setCredentialName(event.target.value)} />
            </label>
            <label>
              {copy.credentialMaterialWriteOnly}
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
        <p className="muted text-xs">{copy.externalApiPoolsSkipL2Probe}</p>
        {error ? <p className="error" role="alert" data-testid="wizard-error">{error}</p> : null}
      </fieldset>
    )
  } else if (step === 'external-probe') {
    stepLabel = copy.externalApiStep3Of4
    primaryLabel = copy.continue
    footerNote = survey ? survey.summary : copy.probeIsOptionalSkippingItStill
    footerExtra = (
      <button type="button" className="btn" data-testid="wizard-run-probe" disabled={busy || probe.loading} onClick={() => void runProbe()}>
        <Zap size={14} aria-hidden="true" /> {copy.probeUpstream}
      </button>
    )
    body = (
      <fieldset className="stack gap-4" disabled={busy} data-testid="wizard-form">
        <p className="hint">
          {copy.calls} <code>client.probeUpstream</code> {copy.throughTheControlPlaneASuccessful}
        </p>
        <p className="muted text-xs">{namespace}/{poolName} · {baseUrl} · probePath {preset?.probePath ?? '/v1/models'}</p>
        {probe.loading ? <p className="muted" role="status">{copy.probing}</p> : null}
        {survey ? (
          <p className={survey.ok ? 'ok wrap-anywhere' : 'error wrap-anywhere'} role="status" data-testid="wizard-probe-result">
            {survey.summary}
          </p>
        ) : null}
        {survey?.controlPlaneUnreachable ? (
          <p className="error" data-testid="wizard-probe-cp-unreachable">
            {copy.controlPlaneNetworkUnreachableCheckControl}
          </p>
        ) : null}
        {!survey?.ok && survey ? (
          <p className="warn" data-testid="wizard-probe-failed">
            {copy.upstreamProbeFailed}{probe.result?.errorCode ? ` · ${probe.result.errorCode}` : ''}{copy.draftsCanStillBeWritten}
          </p>
        ) : null}
        {probe.error ? <p className="error" role="alert" data-testid="wizard-error">{probe.error}</p> : null}
        {probeModels.length ? (
          <p className="muted text-xs" data-testid="wizard-probe-models">
            {probeModels.length} {copy.upstreamModelSAvailableForSync} {probeModels.join(', ')}
          </p>
        ) : null}
        {error ? <p className="error" role="alert" data-testid="wizard-error">{error}</p> : null}
      </fieldset>
    )
  } else if (step === 'self-setup') {
    stepLabel = copy.selfHostedStep2Of4
    primaryLabel = copy.continue
    footerNote = copy.replicaAddressesAreNotPublicModel
    body = (
      <fieldset className="stack gap-4" disabled={busy} data-testid="wizard-form">
        <div className="grid-2">
          <label>
            {copy.namespace}
            <select value={namespace} data-testid="wizard-namespace" onChange={(event) => setNamespace(event.target.value)}>
              {namespaces.map((item) => <option key={item} value={item}>{item}</option>)}
            </select>
          </label>
          <label>
            {copy.providerPreset}
            <select value={presetId} data-testid="wizard-preset" onChange={(event) => applyPreset(event.target.value)}>
              {providerPresets.filter((item) => item.group === 'self_hosted').map((item) => (
                <option key={item.id} value={item.id}>{item.label}</option>
              ))}
            </select>
          </label>
          <label>
            {copy.poolName}
            <input value={poolName} data-testid="wizard-pool-name" onChange={(event) => setPoolName(event.target.value)} />
          </label>
          <label>
            upstreamModel
            <input value={upstreamModel} data-testid="wizard-upstream-model" onChange={(event) => setUpstreamModel(event.target.value)} />
          </label>
        </div>
        <div className="stack gap-2">
          <p className="text-sm font-medium">{copy.replicaEndpoints}</p>
          {endpoints.map((endpoint, index) => (
            <div key={index} className="stack gap-2 rounded-lg border border-slate-200 p-3" data-testid={`wizard-endpoint-${index}`}>
              <div className="grid-2">
                <label>
                  {copy.endpointId}
                  <input value={endpoint.id} data-testid={`wizard-endpoint-id-${index}`} onChange={(event) => updateEndpoint(index, { id: event.target.value })} />
                </label>
                <label className="choice self-end">
                  <input
                    type="checkbox"
                    checked={endpoint.selectable}
                    data-testid={`wizard-endpoint-selectable-${index}`}
                    onChange={(event) => updateEndpoint(index, { selectable: event.target.checked })}
                  />
                  <span>{copy.selectable}</span>
                </label>
              </div>
              <div className="flex items-end gap-2">
                <label className="min-w-0 flex-1">
                  {copy.address}
                  <input value={endpoint.address} data-testid={`wizard-endpoint-address-${index}`} placeholder="http://127.0.0.1:8000" onChange={(event) => updateEndpoint(index, { address: event.target.value })} />
                </label>
                {endpoints.length > 1 ? (
                  <button type="button" className="btn" onClick={() => setEndpoints((prev) => prev.filter((_, at) => at !== index))}>{copy.remove}</button>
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
            {copy.addEndpoint}
          </button>
        </div>
        {error ? <p className="error" role="alert" data-testid="wizard-error">{error}</p> : null}
      </fieldset>
    )
  } else if (step === 'self-plugins') {
    stepLabel = copy.selfHostedStep3Of4
    primaryLabel = copy.continue
    footerNote = copy.onlyPublishableTruePluginsWithMatching
    body = (
      <fieldset className="stack gap-4" disabled={busy} data-testid="wizard-form">
        <fieldset className="choice-card" data-testid="wizard-metrics-collectors">
          <legend>{copy.metricsCollectorsCollectsignals}</legend>
          {metricsOptions(builtinPlugins).length ? null : <p className="hint">{copy.noPublishableMetricsCollectorInThe}</p>}
          {metricsOptions(builtinPlugins).map((plugin) => (
            <label key={pluginKey(plugin)} className="choice">
              <input
                type="checkbox"
                checked={selectedPlugins.metrics.includes(mountActive(plugin))}
                data-testid={`wizard-metrics-${mountActive(plugin)}`}
                onChange={(event) => toggleSelectedPlugin('metrics', mountActive(plugin), '', event.target.checked)}
              />
              <span><code>{mountActive(plugin)}</code> <span className="muted">{copy.publishable}</span></span>
            </label>
          ))}
        </fieldset>
        {L2_STAGES.map((stage) => (
          <fieldset key={stage} className="choice-card" data-testid={`wizard-l2-${stage}`}>
            <legend>L2 {stage} ({stageOptionsLabel(stage)})</legend>
            {l2Options(builtinPlugins, stage).length ? null : <p className="hint">{copy.noPublishable} {stage} {copy.pluginInTheCurrentAdminCatalog}</p>}
            {l2Options(builtinPlugins, stage).map((plugin) => (
              <label key={pluginKey(plugin)} className="choice">
                <input
                  type="checkbox"
                  checked={(selectedPlugins.l2[stage] ?? []).includes(mountActive(plugin))}
                  data-testid={`wizard-l2-${stage}-${mountActive(plugin)}`}
                  onChange={(event) => toggleSelectedPlugin('l2', mountActive(plugin), stage, event.target.checked)}
                />
                <span><code>{mountActive(plugin)}</code> <span className="muted">{copy.publishableStage} {plugin.stages?.join(', ')}</span></span>
              </label>
            ))}
          </fieldset>
        ))}
        <p className="hint" data-testid="wizard-registered-only">
          {copy.registeredOnlyPluginsStayReadOnly}
          {recommendations.registeredOnly.length ? `: ${recommendations.registeredOnly.join(', ')}` : '.'}
        </p>
        {error ? <p className="error" role="alert" data-testid="wizard-error">{error}</p> : null}
      </fieldset>
    )
  } else if (step === 'external-confirm' || step === 'self-confirm') {
    stepLabel = `${path === 'external' ? copy.external : copy.local} · ${copy.confirmStep}`
    primaryLabel = copy.writeDrafts
    footerNote = copy.credentialOptionalBackendpoolEntryModelrouteDrafts
    body = (
      <fieldset className="stack gap-4" disabled={busy} data-testid="wizard-form">
        <div className="grid-2">
          <label>
            {copy.owningEntry}
            <select value={entryChoice} data-testid="wizard-entry-select" onChange={(event) => setEntryChoice(event.target.value)}>
              {entries.map((item) => <option key={item} value={item}>{item} {copy.existing}</option>)}
              <option value={NEW_ENTRY}>{copy.createANewEntryDraft}</option>
            </select>
          </label>
          {entryChoice === NEW_ENTRY ? (
            <label>
              {copy.newEntryName}
              <input value={entryName} data-testid="wizard-entry-name" onChange={(event) => setEntryName(event.target.value)} />
            </label>
          ) : null}
          <label>
            {copy.publicModelName}
            <input value={modelName} data-testid="wizard-model-name" onChange={(event) => setModelName(event.target.value)} />
          </label>
        </div>
        {path === 'external' ? (
          <div className="stack gap-2">
            <p className="text-sm font-medium">{copy.syncModelsFromTheProbeOptional}</p>
            {probeModels.length ? (
              <div className="overflow-x-auto rounded-lg border border-slate-200">
                <table className="data-table" data-testid="wizard-model-mapping">
                  <thead>
                    <tr><th scope="col">{copy.select}</th><th scope="col">{copy.upstreamModel}</th><th scope="col">{copy.publicModelName}</th></tr>
                  </thead>
                  <tbody>
                    {probeModels.map((model, index) => (
                      <tr key={model}>
                        <td>
                          <input
                            type="checkbox"
                            checked={Boolean(selectedModels[model])}
                            aria-label={`${copy.select} ${model}`}
                            data-testid={`wizard-sync-model-${index}`}
                            onChange={(event) => setSelectedModels((prev) => ({ ...prev, [model]: event.target.checked }))}
                          />
                        </td>
                        <td><code className="wrap-anywhere">{model}</code></td>
                        <td>
                          <input
                            value={modelMapping[model] ?? model}
                            aria-label={`${copy.publicNameFor} ${model}`}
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
              <p className="hint" data-testid="wizard-no-models">{copy.noMeasuredUpstreamModelsToSync}</p>
            )}
          </div>
        ) : (
          <p className="hint" data-testid="wizard-self-no-sync">{copy.selfHostedPoolsDoNotSupport}</p>
        )}
        {error ? <p className="error" role="alert" data-testid="wizard-error">{error}</p> : null}
      </fieldset>
    )
  } else {
    stepLabel = copy.draftsWrittenPreviewPublishInReleases
    title = copy.quickSetupWizardDraftsWritten
    subtitle = `${namespace}/${poolName} · ${written.length} ${copy.draftCount}`
    footerNote = copy.previewLocksTheSelectionBeforePublish
    footerExtra = (
      <button
        type="button"
        className="btn btn-primary"
        data-testid="wizard-go-publish"
        onClick={() => { onClose(); onGoPublish() }}
      >
        {copy.goToReleasesGoToPublish} <ChevronRight size={15} aria-hidden="true" />
      </button>
    )
    body = (
      <div className="stack gap-4" data-testid="wizard-done">
        <p className="ok" role="status" data-testid="wizard-drafts-written">
          {copy.done}
        </p>
        <ul className="muted text-sm" data-testid="wizard-written-drafts">
          {written.map((label, index) => <li key={`${label}-${index}`}>{index + 1}. {label} {copy.draft}</li>)}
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
          {copy.reselectPath}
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
      backLabel={firstSubStep ? copy.reselectPath : copy.back}
      onSubmit={primaryLabel ? submit : undefined}
      primaryLabel={primaryLabel}
      primaryDisabled={busy || probe.loading}
      secondaryLabel={copy.cancel}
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
  const copy = setupCopy[useI18n().locale]
  return (
    <button type="button" className="choice-card stack min-w-0 gap-2 wrap-anywhere text-left" data-testid={testId} onClick={onClick}>
      <span className="font-semibold text-slate-950 [[data-theme=dark]_&]:text-slate-100">{title}</span>
      <span className="muted text-xs">{description}</span>
      <span className="muted text-[11px]">{copy.presets} {presets.join(' · ')}</span>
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
