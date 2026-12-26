import type { ListedResource, PluginMount, ResourceKind, RouteTarget, StagePipeline } from '../api/types'

/** Auth plugins with a verified formal request-path call site. */
export const builtinAuthPlugins = ['api-key@builtin'] as const

/** Catalog of auth options that are registered but must not be offered. */
export const unavailableAuthPlugins = ['jwt@builtin', 'forward-auth@builtin'] as const

/** Observer plugins with asynchronous request-path delivery. */
export const builtinObserverPlugins = [
  'access-log@builtin',
  'logobs@builtin',
  'prometheus@builtin',
] as const

export interface L1Preset {
  id: string
  label: string
  description: string
  /** When true, mount failover@builtin ordered by current route targets. */
  withFailover: boolean
}

/** Publishable L1 combinations for the console (Select stays target-derived). */
export const l1Presets: L1Preset[] = [
  {
    id: 'weights',
    label: 'Weighted pool select',
    description: 'Compiler injects weighted@builtin from target weights. Weight 0 is failover-only.',
    withFailover: false,
  },
  {
    id: 'weights-failover',
    label: 'Weighted + failover',
    description: 'Same weights, plus failover@builtin that walks pools in target order on retryable failures.',
    withFailover: true,
  },
]

export function l1PresetById(id: string): L1Preset | undefined {
  return l1Presets.find((preset) => preset.id === id)
}

const l1FailoverRetryKind = 'upstream_not_sent'
export const maxEditableL1FailoverAttempts = 8

/** Match only pipelines that the preset editor can faithfully regenerate. */
export function l1PresetForPipeline(pipeline: StagePipeline | undefined, targets: RouteTarget[]): string {
  if (Object.entries(pipeline ?? {}).some(([stage, mounts]) =>
    stage !== 'failover' && (!['match', 'filter', 'select', 'admit'].includes(stage) || !Array.isArray(mounts) || mounts.length > 0),
  )) return 'custom'

  const failover = pipeline?.failover ?? []
  if (failover.length === 0) return 'weights'
  const mount = failover[0]
  if (failover.length !== 1 || mount?.active !== 'failover@builtin' ||
      Object.keys(mount).some((key) => key !== 'active' && key !== 'config')) return 'custom'

  const config = mount.config
  if (!config || typeof config !== 'object' || Object.keys(config).length !== 3 ||
      !('order' in config) || !('maxAttempts' in config) || !('retryOn' in config)) return 'custom'
  const { order, maxAttempts, retryOn } = config
  const targetOrder = l1TargetOrder(targets)
  return targetOrder.length > 0 &&
    Array.isArray(order) && order.length === targetOrder.length &&
    targetOrder.every((pool, index) => pool === order[index]) &&
    isEditableFailoverAttempts(maxAttempts) &&
    Array.isArray(retryOn) && retryOn.length === 1 && retryOn[0] === l1FailoverRetryKind
    ? 'weights-failover' : 'custom'
}

/** Build the publishable L1 pipeline for a preset and the current targets. */
export function buildL1Pipeline(
  presetId: string,
  targets: RouteTarget[],
  options?: { maxAttempts?: number },
): StagePipeline {
  const preset = l1PresetById(presetId)
  if (!preset?.withFailover) return {}
  const order = l1TargetOrder(targets)
  if (order.length === 0) return {}
  const maxAttempts = Math.max(1, options?.maxAttempts ?? Math.min(order.length, 3))
  return {
    failover: [{
      active: 'failover@builtin',
      config: {
        order,
        maxAttempts,
        retryOn: [l1FailoverRetryKind],
      },
    }],
  }
}

function l1TargetOrder(targets: RouteTarget[]): string[] {
  return targets.map((target) => target.pool.trim()).filter(Boolean)
}

function isEditableFailoverAttempts(value: unknown): value is number {
  return typeof value === 'number' && Number.isInteger(value) && value >= 1 && value <= maxEditableL1FailoverAttempts
}

export function failoverMaxAttempts(pipeline?: StagePipeline): number {
  const config = pipeline?.failover?.[0]?.config
  return config && typeof config === 'object' && 'maxAttempts' in config && isEditableFailoverAttempts(config.maxAttempts)
    ? config.maxAttempts : 2
}

export interface L2Preset {
  id: string
  label: string
  description: string
  pipeline: StagePipeline
}

/** Only publishable self-hosted L2 combinations are offered in the console. */
export const l2Presets: L2Preset[] = [
  {
    id: 'baseline',
    label: 'Healthy + least request + pick',
    description: 'Filter unhealthy endpoints, score by local in-flight load, then pick one endpoint.',
    pipeline: {
      filter: [{ active: 'healthy@builtin' }],
      score: [{ active: 'least-request@builtin' }],
      pick: [{ active: 'pick@builtin' }],
    },
  },
  {
    id: 'prefix-cache',
    label: 'Baseline + prefix cache preference',
    description: 'Adds an optional, approximate endpoint-level prefix cache bonus to the load baseline.',
    pipeline: {
      filter: [{ active: 'healthy@builtin' }],
      score: [
        { active: 'least-request@builtin' },
        { active: 'prefix-cache@builtin', config: { optional: true } },
      ],
      pick: [{ active: 'pick@builtin' }],
    },
  },
  {
    id: 'healthy-only',
    label: 'Healthy filter only',
    description: 'Drop unhealthy endpoints; no score/pick stages (fine for a single endpoint).',
    pipeline: {
      filter: [{ active: 'healthy@builtin' }],
    },
  },
]

/** Publishable L2 stage plugins that the stage editor may toggle. */
export const l2StageCatalog = {
  filter: [
    { active: 'healthy@builtin', label: 'healthy — drop unhealthy endpoints' },
  ],
  score: [
    { active: 'least-request@builtin', label: 'least-request — prefer lower in-flight load' },
    { active: 'prefix-cache@builtin', label: 'prefix-cache — optional cache affinity bonus', optionalConfig: true },
  ],
  pick: [
    { active: 'pick@builtin', label: 'pick — choose one endpoint from scores' },
  ],
} as const

export type L2StageKey = keyof typeof l2StageCatalog

export function l2PresetById(id: string): L2Preset | undefined {
  return l2Presets.find((preset) => preset.id === id)
}

/** Identify a preset from a saved pipeline so editing does not discard it. */
export function l2PresetForPipeline(pipeline?: StagePipeline): string {
  if (!pipeline) return 'baseline'
  const match = l2Presets.find((preset) => samePipeline(preset.pipeline, pipeline))
  return match?.id ?? 'custom'
}

export function samePipeline(left: StagePipeline, right: StagePipeline): boolean {
  const keys = ['filter', 'score', 'pick', 'postSchedule'] as const
  if (Object.keys(right).some((key) => !keys.some((known) => known === key))) return false
  return keys.every((key) => JSON.stringify(left[key] ?? []) === JSON.stringify(right[key] ?? []))
}

export function pipelineHasMount(pipeline: StagePipeline | undefined, stage: L2StageKey, active: string): boolean {
  return (pipeline?.[stage] ?? []).some((mount) => mount.active === active)
}

/** Toggle one publishable L2 mount while keeping sibling mounts. */
export function toggleL2Mount(
  pipeline: StagePipeline,
  stage: L2StageKey,
  active: string,
  enabled: boolean,
  options?: { optionalConfig?: boolean },
): StagePipeline {
  const current = [...(pipeline[stage] ?? [])]
  const without = current.filter((mount) => mount.active !== active)
  if (!enabled) return { ...pipeline, [stage]: without }
  const mount: PluginMount = { active }
  if (options?.optionalConfig) mount.config = { optional: true }
  return { ...pipeline, [stage]: [...without, mount] }
}

/** Keep values that are already stored even if they are no longer publishable. */
export function withCurrent(options: string[], current: Array<string | undefined>): string[] {
  const seen = new Set(options)
  const extra = current.flatMap((value) => (value && !seen.has(value) ? [value] : []))
  return [...extra, ...options]
}

export function namesInNamespace(resources: ListedResource[], kind: ResourceKind, namespace: string): string[] {
  const ns = namespace.trim() || 'default'
  return resources
    .filter((item) => item.kind === kind && item.meta.namespace === ns)
    .map((item) => item.meta.name)
    .filter((name, index, all) => all.indexOf(name) === index)
    .sort()
}

export function knownNamespaces(resources: ListedResource[]): string[] {
  const names = new Set<string>(['default'])
  for (const resource of resources) {
    if (resource.meta.namespace) names.add(resource.meta.namespace)
  }
  return [...names].sort()
}

export function observerActives(mounts?: PluginMount[]): string[] {
  return (mounts ?? []).map((mount) => mount.active).filter(Boolean)
}

export function buildObserverMounts(actives: string[], previous?: PluginMount[]): PluginMount[] {
  return actives.map((active) => {
    const kept = previous?.find((mount) => mount.active === active)
    return kept ? { ...kept } : { active }
  })
}
