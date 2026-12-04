import type { BackendPoolSpec, CredentialWrite, EntrySpec, ModelRouteSpec } from '../api/types'
import { validateEntrySpec } from './validation'

type ResourceConfig =
  | { kind: 'entry'; spec: EntrySpec }
  | { kind: 'pool'; spec: BackendPoolSpec }
  | { kind: 'route'; entryId: string; spec: ModelRouteSpec }
  | { kind: 'credential'; write: CredentialWrite }

export type NewResource = ResourceConfig & { namespace: string; name: string }
export type NewResourceKind = NewResource['kind']

export function readResourceDraft(kind: NewResourceKind, fields: FormData): NewResource {
  const field = (name: string) => String(fields.get(name) ?? '').trim()
  const required = (name: string, label: string) => {
    const value = field(name)
    if (!value) throw new Error(`${label} is required.`)
    return value
  }
  const namespace = field('namespace')
  const name = field('name')
  if (!isSegment(namespace) || !isSegment(name)) {
    throw new Error('Namespace and name must not contain spaces or slashes, or be "." or "..".')
  }
  const identity = { namespace, name }

  switch (kind) {
    case 'entry': {
      const auth = field('callerAuth')
      if (auth !== 'anonymous' && auth !== 'plugin') {
        throw new Error('Choose how callers authenticate before saving the entry.')
      }
      const plugin = field('authPlugin')
      if (auth === 'plugin' && !plugin) throw new Error('Authentication plugin is required.')
      const spec: EntrySpec = {
        releaseGroup: field('releaseGroup'),
        listener: field('listener'),
        host: field('host'),
        pathPrefix: field('pathPrefix'),
        matchMode: field('matchMode'),
        protocol: { active: field('protocol') },
        ...(auth === 'plugin' ? { primaryAuth: { active: plugin } } : {}),
      }
      const invalid = validateEntrySpec(spec)[0]
      if (invalid) throw new Error(invalid.message)
      return { kind, ...identity, spec }
    }
    case 'pool': {
      const address = field('endpoint')
      if (!/^https?:\/\/[^/\\]/iu.test(address) || address.includes('\\')) {
        throw new Error('Enter an absolute HTTP or HTTPS endpoint URL.')
      }
      let endpoint: URL
      try {
        endpoint = new URL(address)
      } catch {
        throw new Error('Enter a valid HTTP or HTTPS endpoint URL.')
      }
      if (!['http:', 'https:'].includes(endpoint.protocol) || !endpoint.hostname ||
          endpoint.username || endpoint.password || endpoint.search || endpoint.hash) {
        throw new Error('Use an HTTP or HTTPS endpoint URL without credentials, a query, or a fragment.')
      }
      const credentialRef = field('credentialRef')
      if (credentialRef && !isSegment(credentialRef)) {
        throw new Error('Enter a credential name in the same namespace.')
      }
      return {
        kind, ...identity,
        spec: {
          kind: field('poolKind'),
          protocol: { active: required('protocol', 'Protocol plugin') },
          upstreamModel: field('upstreamModel') || undefined,
          upstreamAuth: credentialRef ? 'credential' : 'none',
          credentialRef: credentialRef || undefined,
          capabilities: { operation: required('operation', 'Operation ID'), ...(fields.has('streaming') ? { streaming: 'true' } : {}) },
          staticEndpoints: [{ id: 'primary', generation: '1', address, selectable: true }],
          l2Pipeline: {},
        },
      }
    }
    case 'route': {
      const entryId = field('entry')
      const pool = field('pool')
      if (!isSegment(entryId) || !isSegment(pool)) {
        throw new Error('Enter an entry name and a backend pool name in the same namespace.')
      }
      const model = field('model')
      const routeKey = field('routeKey')
      if (!model && !routeKey) throw new Error('Enter a model name or an explicit route key.')
      return {
        kind, ...identity, entryId,
        spec: {
          model: model || undefined,
          routeKey: routeKey || undefined,
          operationId: required('operation', 'Operation ID'),
          targets: [{ pool, weight: 100 }],
          l1Pipeline: {},
        },
      }
    }
    case 'credential': {
      const material = String(fields.get('material') ?? '')
      if (!material) throw new Error('Credential material is required.')
      return { kind, ...identity, write: { material } }
    }
  }
}

function isSegment(value: string): boolean {
  return value !== '.' && value !== '..' && /^[^\s/\\]+$/u.test(value)
}
