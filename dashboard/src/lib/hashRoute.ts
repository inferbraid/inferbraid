import type { ResourceKind } from '../api/types'
import type { WorkspaceView } from '../components/SideNav'

const VALID_VIEWS: ReadonlySet<string> = new Set([
  'overview',
  'caller-keys',
  'entry',
  'route',
  'pool',
  'credential',
  'plugin',
  'publish',
  'explain',
])

const RESOURCE_VIEWS: ReadonlySet<string> = new Set([
  'entry',
  'route',
  'pool',
  'credential',
])

export interface HashRoute {
  view: WorkspaceView
  namespace?: string
  name?: string
}

export function parseHashRoute(hash: string): HashRoute {
  const trimmed = hash.replace(/^#\/?/, '').trim()
  if (!trimmed) return { view: 'overview' }
  const parts = trimmed.split('/').filter(Boolean).map(decodeSegment)
  const first = parts[0]
  if (!first || !VALID_VIEWS.has(first)) return { view: 'overview' }
  const view = first as WorkspaceView
  if (RESOURCE_VIEWS.has(view) && parts.length >= 3) {
    return { view, namespace: parts[1], name: parts[2] }
  }
  return { view }
}

export function formatHashRoute(route: HashRoute): string {
  if (route.namespace && route.name && RESOURCE_VIEWS.has(route.view)) {
    return `#/${route.view}/${encodeURIComponent(route.namespace)}/${encodeURIComponent(route.name)}`
  }
  return `#/${route.view}`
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
