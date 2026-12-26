import type { BuiltinPluginInfo } from '../api/types'

/**
 * Helpers for the live Admin plugin catalog (`GET /admin/v1/plugins`).
 *
 * Mount lists are always derived from the catalog: a plugin may only be
 * offered when the compiler marks it publishable, its category matches the
 * owning resource, and it declares at least one of the required stages.
 * Registered-only plugins and the host-owned telemetry observer stay read-only.
 */

export const AUTH_STAGE = 'Authenticate'
export const OBSERVER_STAGE = 'ConsumeEvents'
export const METRICS_STAGE = 'CollectSignals'
export const UPSTREAM_EXECUTE_STAGE = 'Execute'
export const L1_STAGES = ['Match', 'Filter', 'Select', 'Admit', 'Failover', 'RequestAdmit'] as const

export const L2_STAGE_NAMES = {
  filter: 'Filter',
  score: 'Score',
  pick: 'Pick',
} as const

export type L2StageName = keyof typeof L2_STAGE_NAMES

/** Category aliases accepted by Admin (sdk/go/plugin.Category) and the console. */
export const pluginCategories = [
  { id: 'all', label: 'All' },
  { id: 'auth', label: 'Auth' },
  { id: 'l1', label: 'L1' },
  { id: 'l2', label: 'L2' },
  { id: 'protocol', label: 'Protocol' },
  { id: 'metrics', label: 'Metrics' },
  { id: 'observer', label: 'Observer' },
  { id: 'upstream_executor', label: 'External / Upstream Executor' },
] as const

export type PluginCategoryId = (typeof pluginCategories)[number]['id']

export type PluginSource = 'all' | 'builtin' | 'external'

/** `name@version`, with the compiler's builtin key form preserved. */
export function pluginKey(plugin: BuiltinPluginInfo): string {
  return plugin.key || `${plugin.name}@${plugin.version}`
}

export function normalizedCategory(plugin: BuiltinPluginInfo): string {
  return (plugin.category ?? '').toLowerCase()
}

export function pluginStages(plugin: BuiltinPluginInfo): string[] {
  return (plugin.stages ?? []).map((stage) => stage.trim()).filter(Boolean)
}

/** The telemetry observer is a host-side instance, never an Entry mount. */
export function isHostManaged(plugin: BuiltinPluginInfo): boolean {
  const state = (plugin.state ?? '').toLowerCase().replace(/[_\s-]/g, '')
  const key = pluginKey(plugin).toLowerCase()
  return state === 'hostmanaged' ||
    key === 'telemetry@builtin' ||
    (plugin.name === 'telemetry' && plugin.runtime === 'builtin')
}

export function isExternalPlugin(plugin: BuiltinPluginInfo): boolean {
  const runtime = (plugin.runtime ?? '').toLowerCase()
  return runtime !== 'builtin' || !pluginKey(plugin).endsWith('@builtin')
}

export function pluginState(plugin: BuiltinPluginInfo): 'Host-Managed' | 'Publishable' | 'Registered' {
  if (isHostManaged(plugin)) return 'Host-Managed'
  return plugin.publishable === true ? 'Publishable' : 'Registered'
}

/** A category filter matches the Admin category and its console alias. */
export function categoryMatches(plugin: BuiltinPluginInfo, category: string): boolean {
  if (!category || category === 'all') return true
  const actual = normalizedCategory(plugin)
  const wanted = category.toLowerCase()
  if (actual === wanted) return true
  if (wanted === 'metrics') return actual === 'metrics_collector'
  if (wanted === 'upstream_executor') return actual === 'upstream_executor' || actual === 'external'
  return false
}

export interface PublishableFilter {
  category?: string
  /** At least one of these stages must be declared. */
  stages?: readonly string[]
}

/**
 * `publishable === true && category === ... && stages.includes(...)`.
 * Host-managed and registered-only entries are never returned.
 */
export function publishablePlugins(
  catalog: BuiltinPluginInfo[] | undefined,
  filter: PublishableFilter = {},
): BuiltinPluginInfo[] {
  return (catalog ?? []).filter((plugin) => {
    if (plugin.publishable !== true || isHostManaged(plugin)) return false
    if (!categoryMatches(plugin, filter.category ?? 'all')) return false
    if (!filter.stages?.length) return true
    const stages = pluginStages(plugin).map((stage) => stage.toLowerCase())
    return filter.stages.some((stage) => stages.includes(stage.toLowerCase()))
  })
}

/** Publishable plugins for one L2 stage (Filter / Score / Pick). */
export function l2StagePlugins(
  catalog: BuiltinPluginInfo[] | undefined,
  stage: L2StageName,
): BuiltinPluginInfo[] {
  return publishablePlugins(catalog, { category: 'l2', stages: [L2_STAGE_NAMES[stage]] })
}

/** Metrics collectors write signals into the data-plane runtime view. */
export function metricsCollectorPlugins(catalog: BuiltinPluginInfo[] | undefined): BuiltinPluginInfo[] {
  return publishablePlugins(catalog, { category: 'metrics', stages: [METRICS_STAGE] })
}

export function authPlugins(catalog: BuiltinPluginInfo[] | undefined): BuiltinPluginInfo[] {
  return publishablePlugins(catalog, { category: 'auth', stages: [AUTH_STAGE] })
}

export function observerPlugins(catalog: BuiltinPluginInfo[] | undefined): BuiltinPluginInfo[] {
  return publishablePlugins(catalog, { category: 'observer', stages: [OBSERVER_STAGE] })
}

export function l1Plugins(catalog: BuiltinPluginInfo[] | undefined): BuiltinPluginInfo[] {
  return publishablePlugins(catalog, { category: 'l1', stages: L1_STAGES })
}

/** Resolve config schema from the live Admin catalog. */
export function schemaForPlugin(
  catalog: BuiltinPluginInfo[] | undefined,
  active: string,
): Record<string, unknown> | undefined {
  const plugin = findPlugin(catalog, active)
  return approvedSchema(plugin) ? plugin?.configSchema : undefined
}

export function findPlugin(
  catalog: BuiltinPluginInfo[] | undefined,
  active: string,
): BuiltinPluginInfo | undefined {
  return catalog?.find((item) =>
    pluginKey(item) === active || item.key === active || `${item.name}@${item.version}` === active,
  )
}

/** True when a JSON Schema has form-renderable properties. */
export function hasSchemaFields(schema: Record<string, unknown> | undefined): boolean {
  if (!schema || typeof schema !== 'object') return false
  const properties = schema.properties
  if (!properties || typeof properties !== 'object' || Array.isArray(properties)) return false
  return Object.keys(properties as Record<string, unknown>).length > 0
}

/** Published mount identity for a catalog entry. */
export function mountActive(plugin: BuiltinPluginInfo): string {
  return plugin.runtime === 'builtin'
    ? `${plugin.name}@builtin`
    : pluginKey(plugin)
}

export function approvedSchema(plugin?: BuiltinPluginInfo) {
  if (plugin?.schemaStatus !== 'approved' || plugin.sensitivePolicy !== 'deny') return false
  const schema = plugin.configSchema
  if (!schema || typeof schema !== 'object' || Array.isArray(schema)) return false
  let remaining = 512
  function bounded(value: unknown, depth: number): boolean {
    if (--remaining < 0 || depth > 12) return false
    if (typeof value === 'string') return value.length <= 4096
    if (!value || typeof value !== 'object') return true
    for (const key in value) {
      if (key.length > 256 || ['$ref', '$dynamicRef', '__proto__', 'prototype', 'constructor'].includes(key) ||
          !bounded((value as Record<string, unknown>)[key], depth + 1)) return false
    }
    return true
  }
  return bounded(schema, 0)
}
