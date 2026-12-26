import type {
  BuiltinPluginInfo, Endpoint, PluginMount, ProbeUpstreamResponse, StagePipeline,
} from '../../api/types'
import type { NewResource } from '../../lib/createResource'
import {
  L2_STAGE_NAMES, METRICS_STAGE, categoryMatches, l2StagePlugins,
  metricsCollectorPlugins, mountActive, pluginKey, publishablePlugins,
  type L2StageName,
} from '../../lib/pluginSchema'
import { buildPresetResource, type ProviderPreset } from '../../lib/providerPresets'

export type WizardPath = 'external' | 'self_hosted'

export const L2_STAGES = ['filter', 'score', 'pick'] as const satisfies readonly L2StageName[]

export interface WizardSelectedPlugins {
  metrics: string[]
  l2: Record<L2StageName, string[]>
}

export interface WizardPluginRecommendations {
  recommended: WizardSelectedPlugins
  /** Read-only catalog entries that must never become mounts. */
  registeredOnly: string[]
}

/**
 * Recommendations come exclusively from publishable catalog entries whose
 * category and declared stages match the owning resource. Registered-only
 * plugins are reported for read-only display, never as selectable mounts.
 */
export function pluginRecommendations(catalog?: BuiltinPluginInfo[]): WizardPluginRecommendations {
  const recommended: WizardSelectedPlugins = {
    metrics: metricsCollectorPlugins(catalog).slice(0, 1).map(mountActive),
    l2: { filter: [], score: [], pick: [] },
  }
  for (const stage of L2_STAGES) {
    recommended.l2[stage] = l2StagePlugins(catalog, stage).slice(0, 1).map(mountActive)
  }
  const registeredOnly = (catalog ?? [])
    .filter((plugin) => plugin.publishable !== true &&
      (categoryMatches(plugin, 'l2') || categoryMatches(plugin, 'metrics')))
    .map(pluginKey)
  return { recommended, registeredOnly }
}

/** Available mounts are filtered once more by category / stages before writing. */
export function buildRecommendedMounts(
  catalog: BuiltinPluginInfo[] | undefined,
  selected: WizardSelectedPlugins,
): { metricsCollectors: PluginMount[]; l2Pipeline: StagePipeline } {
  const metricOptions = new Set(metricsCollectorPlugins(catalog).map(mountActive))
  const metricsCollectors = selected.metrics
    .filter((active) => metricOptions.has(active))
    .map((active) => ({ active }))
  const l2Pipeline: StagePipeline = {}
  for (const stage of L2_STAGES) {
    const allowed = new Set(l2StagePlugins(catalog, stage).map(mountActive))
    const mounts = selected.l2[stage]
      .filter((active) => allowed.has(active))
      .map((active) => ({ active }))
    if (mounts.length) l2Pipeline[stage] = mounts
  }
  return { metricsCollectors, l2Pipeline }
}

/** Publishable L2 candidates for one stage (Filter / Score / Pick). */
export function l2Options(catalog: BuiltinPluginInfo[] | undefined, stage: L2StageName): BuiltinPluginInfo[] {
  return publishablePlugins(catalog, { category: 'l2', stages: [L2_STAGE_NAMES[stage]] })
}

/** Publishable metrics_collector / CollectSignals candidates. */
export function metricsOptions(catalog: BuiltinPluginInfo[] | undefined): BuiltinPluginInfo[] {
  return publishablePlugins(catalog, { category: 'metrics', stages: [METRICS_STAGE] })
}

export interface WizardEntryInput {
  /** Name of the owning entry (existing or newly created). */
  name: string
  create: boolean
  releaseGroup: string
}

export interface WizardDraftInput {
  path: WizardPath
  preset: ProviderPreset
  namespace: string
  poolName: string
  /** External upstream base URL. */
  baseUrl?: string
  /** Self-hosted upstream model sent to replicas. */
  upstreamModel?: string
  endpoints?: Endpoint[]
  /** Optional new Credential draft; its name also becomes the pool's credentialRef. */
  credential?: { name: string; material: string }
  /** Existing same-namespace Credential chosen instead of a new draft. */
  credentialRef?: string
  metricsCollectors: PluginMount[]
  l2Pipeline: StagePipeline
  entry: WizardEntryInput
  modelName: string
  /** Upstream probe models mapped to public model names. */
  syncedModels?: { upstream: string; publicName: string }[]
}

/**
 * Standard declarations in dependency order:
 * Credential (optional) → BackendPool → Entry → ModelRoute.
 * Every entry is written through the host's createResource/onCreate path,
 * so Draft → Preview → Publish is never bypassed.
 */
export function buildWizardDrafts(input: WizardDraftInput): NewResource[] {
  const { namespace, poolName, entry } = input
  const drafts: NewResource[] = []
  const credentialRef = input.credential?.name ?? input.credentialRef ?? ''
  if (input.credential) {
    drafts.push({
      kind: 'credential',
      namespace,
      name: input.credential.name,
      write: { material: input.credential.material },
    })
  }
  // The gateway rewrites the model for the entire pool, never per route.
  const synced = input.syncedModels ?? []
  const alias = synced.find(item => item.publicName !== item.upstream)
  if (alias && synced.length !== 1) throw new Error('Aliases require a dedicated pool.')
  const upstreamModel = input.path === 'external' ? alias?.upstream : input.upstreamModel
  drafts.push(buildPresetResource(input.preset, {
    namespace,
    name: poolName,
    address: input.baseUrl ?? '',
    ...(upstreamModel ? { upstreamModel } : {}),
    ...(credentialRef ? { credentialRef } : {}),
    ...(input.path === 'self_hosted' ? { endpoints: input.endpoints } : {}),
    metricsCollectors: input.path === 'external' ? [] : input.metricsCollectors,
    l2Pipeline: input.path === 'external' ? {} : input.l2Pipeline,
  }))
  if (entry.create) {
    drafts.push({
      kind: 'entry',
      namespace,
      name: entry.name,
      spec: {
        releaseGroup: entry.releaseGroup || 'default',
        listener: 'data',
        host: '*',
        pathPrefix: '/',
        matchMode: 'by_model',
        protocol: { active: 'openai-chat@builtin' },
        authMode: 'public',
        primaryAuth: { active: 'api-key@builtin', config: { header: 'Authorization', useGlobalKeys: true } },
      },
    })
  }
  const targets = [{ pool: poolName, weight: 100 }]
  const names = synced.length ? synced.map(item => item.publicName) : [input.modelName]
  for (const name of names) {
    drafts.push({
      kind: 'route',
      namespace,
      name,
      entryId: entry.name,
      spec: { model: name, operationId: 'openai.chat', targets, l1Pipeline: {} },
    })
  }
  return drafts
}

const CONTROL_PLANE_UNREACHABLE = 'control_plane_network_unreachable'

export interface ProbeSummary {
  summary: string
  ok: boolean
  controlPlaneUnreachable: boolean
}

/** Inline probe badge: control-plane origin, status, latency and model count. */
export function describeProbe(result: ProbeUpstreamResponse, labels = { failed: 'Failed', models: 'models' }): ProbeSummary {
  const models = result.modelCount ?? result.models?.length ?? '—'
  const summary = `probeOrigin: ${result.probeOrigin || 'control-plane'} · ${result.ok ? 'OK' : labels.failed}` +
    ` · ${result.statusCode ?? '—'} · ${result.latencyMs ?? '—'} ms · ${models} ${labels.models}`
  return {
    summary,
    ok: result.ok,
    controlPlaneUnreachable: !result.ok && result.errorCode === CONTROL_PLANE_UNREACHABLE,
  }
}
