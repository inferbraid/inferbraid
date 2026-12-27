import type { ResourceKind } from '../api/types'
import type { WorkspaceView } from '../components/SideNav'

/**
 * Canonical paths from the final design, with legacy singular aliases kept for
 * existing deep links (for example #/pool/default/primary).
 */
const PATH_TO_VIEW: Readonly<Record<string, WorkspaceView>> = {
  overview: 'overview',
  logs: 'logs',
  models: 'models',
  'caller-keys': 'caller-keys',
  playground: 'explain',
  explain: 'explain',
  credentials: 'credential',
  credential: 'credential',
  pools: 'pool',
  pool: 'pool',
  entries: 'entry',
  entry: 'entry',
  routes: 'route',
  route: 'route',
  'plugin-versions': 'plugin',
  plugin: 'plugin',
  plugins: 'plugins',
  publish: 'publish',
  releases: 'releases',
  revocations: 'revocations',
}

/** Canonical (plural) hash path for each internal view. */
export const CANONICAL_VIEW_PATHS: Readonly<Record<WorkspaceView, string>> = {
  overview: 'overview',
  logs: 'logs',
  models: 'models',
  'caller-keys': 'caller-keys',
  explain: 'playground',
  credential: 'credentials',
  pool: 'pools',
  entry: 'entries',
  route: 'routes',
  plugin: 'plugin-versions',
  plugins: 'plugins',
  publish: 'publish',
  releases: 'releases',
  revocations: 'revocations',
}

const RESOURCE_VIEWS: ReadonlySet<string> = new Set([
  'entry',
  'route',
  'pool',
  'credential',
])

/** Only non-sensitive, redacted request-log filters are carried in the hash. */
export interface LogsHashFilter {
  releaseGroup?: string
  routeKey?: string
  poolId?: string
  subject?: string
  namespace?: string
  statusClass?: string
  operationId?: string
  requestId?: string
  window?: string
  from?: string
  to?: string
}

export interface HashRoute {
  view: WorkspaceView
  releaseGroup?: string
  namespace?: string
  name?: string
  logsFilter?: LogsHashFilter
}

const LOGS_FILTER_FIELDS = [
  'releaseGroup', 'routeKey', 'poolId', 'subject', 'namespace', 'statusClass', 'operationId', 'requestId', 'window', 'from', 'to',
] as const satisfies readonly (keyof LogsHashFilter)[]

const FILTER_ALIASES: Record<keyof LogsHashFilter, string[]> = {
  releaseGroup: ['releaseGroup'],
  routeKey: ['routeKey', 'route'],
  poolId: ['poolId', 'pool'],
  subject: ['subject'],
  namespace: ['namespace', 'ns'],
  statusClass: ['statusClass', 'status'],
  operationId: ['operationId', 'operation'],
  requestId: ['requestId', 'request'],
  window: ['window'],
  from: ['from'],
  to: ['to'],
}

export function parseHashRoute(hash: string): HashRoute {
  const trimmed = hash.replace(/^#\/?/, '').trim()
  if (!trimmed) return { view: 'overview' }
  let path = trimmed
  let query = ''
  const queryAt = trimmed.indexOf('?')
  if (queryAt >= 0) {
    path = trimmed.slice(0, queryAt)
    query = trimmed.slice(queryAt + 1)
  }
  const parts = path.split('/').filter(Boolean).map(decodeSegment)
  const first = parts[0]
  if (!first) return { view: 'overview' }
  const view = PATH_TO_VIEW[first.toLowerCase()]
  if (!view) return { view: 'overview' }
  const params = new URLSearchParams(query)
  const logsFilter = view === 'logs' && query ? parseLogsFilter(params) : undefined
  if (RESOURCE_VIEWS.has(view) && parts.length >= 3) {
    return logsFilter
      ? { view, namespace: parts[1], name: parts[2], logsFilter }
      : { view, namespace: parts[1], name: parts[2] }
  }
  // A view-level namespace query keeps Overview and Request Logs in sync.
  const releaseGroup = view === 'caller-keys' || view === 'releases' || view === 'overview' ? pickParam(params, 'releaseGroup') : undefined
  const namespace = view === 'logs' ? undefined : pickParam(params, 'namespace', 'ns')
  return {
    view,
    ...(namespace ? { namespace } : {}),
    ...(logsFilter ? { logsFilter } : {}),
    ...(releaseGroup ? { releaseGroup } : {}),
  }
}

/** Backwards-compatible formatter; deep links keep their legacy singular path. */
export function formatHashRoute(route: HashRoute): string {
  return formatRoute(route, legacyViewPath(route.view))
}

/** Formatter used by the shell for navigation: canonical design paths. */
export function formatCanonicalHashRoute(route: HashRoute): string {
  return formatRoute(route, CANONICAL_VIEW_PATHS[route.view])
}

export function formatViewHashRoute(view: WorkspaceView): string {
  return `#/${CANONICAL_VIEW_PATHS[view]}`
}

function formatRoute(route: HashRoute, path: string): string {
  if (route.namespace && route.name && RESOURCE_VIEWS.has(route.view)) {
    return `#/${path}/${encodeURIComponent(route.namespace)}/${encodeURIComponent(route.name)}`
  }
  let base = `#/${path}`
  const filter = route.view === 'logs'
    ? { ...(route.namespace ? { namespace: route.namespace } : {}), ...route.logsFilter }
    : undefined
  if (filter) {
    const qs = formatLogsFilter(filter)
    if (qs) base += `?${qs}`
  } else if (route.namespace && !route.name && route.view !== 'logs') {
    base += `?namespace=${encodeURIComponent(route.namespace)}`
  }
  if (route.releaseGroup && (route.view === 'overview' || route.view === 'releases' || route.view === 'caller-keys')) {
    base += `${base.includes('?') ? '&' : '?'}releaseGroup=${encodeURIComponent(route.releaseGroup)}`
  }
  return base
}

/** Legacy singular path for #/pool deep links and the #/pool view alias. */
function legacyViewPath(view: WorkspaceView): string {
  return view === 'pool' ? 'pool' : CANONICAL_VIEW_PATHS[view]
}

function isRangeField(field: keyof LogsHashFilter) {
  return field === 'window' || field === 'from' || field === 'to'
}

function formatLogsFilter(filter: LogsHashFilter): string {
  const params = new URLSearchParams()
  for (const field of LOGS_FILTER_FIELDS) {
    const value = filter[field]
    if (value || (value === '' && isRangeField(field))) params.set(field, value)
  }
  return params.toString()
}

function parseLogsFilter(params: URLSearchParams): LogsHashFilter | undefined {
  const result: LogsHashFilter = {}
  for (const field of LOGS_FILTER_FIELDS) {
    // Keep empty or ambiguous ranges invalid across hash normalization.
    if (isRangeField(field)) {
      const values = params.getAll(field)
      if (values.length) result[field] = values.length === 1 ? values[0].trim() : ''
      continue
    }
    const value = pickParam(params, ...FILTER_ALIASES[field])
    if (value) result[field] = value
  }
  return Object.keys(result).length ? result : undefined
}

function pickParam(params: URLSearchParams, ...keys: string[]): string | undefined {
  for (const key of keys) {
    const value = params.get(key)?.trim()
    if (value) return value
  }
  return undefined
}

export function isInspectableResourceView(view: WorkspaceView): view is Exclude<ResourceKind, 'plugin'> {
  return RESOURCE_VIEWS.has(view)
}

function decodeSegment(value: string): string {
  try {
    return decodeURIComponent(value)
  } catch {
    return value
  }
}
