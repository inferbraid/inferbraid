import type {
  APIError,
  BackendPool,
  BackendPoolSpec,
  CallerKey,
  CallerKeyWrite,
  Credential,
  Entry,
  ExplainResponse,
  ModelRoute,
  ModelRouteSpec,
  PreviewResponse,
  Release,
  ReleaseRequest,
  Snapshot,
  Status,
} from './types'
import { ErrorCodes } from './types'

/**
 * In-memory Admin contract fixture for Dashboard unit/component tests.
 * Mirrors the same paths and error codes as api/admin/v1.
 */
export interface FixtureState {
  tokenRequired: boolean
  allowedToken: string
  entries: Record<string, Entry>
  routes: Record<string, ModelRoute>
  pools: Record<string, BackendPool>
  credentials: Record<string, Credential>
  callerKeys?: Record<string, CallerKey>
  releases: Record<string, Release>
  status: Status
  snapshot: Snapshot
  explainStub: ExplainResponse
}

export function createDefaultFixtureState(): FixtureState {
  const entry: Entry = {
    meta: {
      namespace: 'default',
      name: 'chat',
      uid: 'entry-1',
      revision: 'rev-entry-1',
      source: { kind: 'api' },
    },
    spec: {
      releaseGroup: 'default',
      listener: 'http',
      host: 'api.example.com',
      pathPrefix: '/v1',
      matchMode: 'prefix',
      protocol: { active: 'openai-chat@builtin' },
    },
  }

  const crdPool: BackendPool = {
    meta: {
      namespace: 'default',
      name: 'gpu-pool',
      uid: 'pool-crd-1',
      revision: 'rev-pool-1',
      source: {
        kind: 'crd',
        externalId: 'k8s:default/gpu-pool@uid-abc',
        generation: '3',
      },
    },
    spec: {
      kind: 'local',
      protocol: { active: 'openai-upstream@builtin' },
      l2Pipeline: {},
    },
  }

  const credential: Credential = {
    meta: {
      namespace: 'default',
      name: 'upstream-key',
      uid: 'cred-1',
      revision: 'rev-cred-1',
      source: { kind: 'api' },
    },
    versions: [
      {
        version: 'v1',
        status: 'active',
        maskedMetadata: { owner: '[redacted]' },
      },
    ],
  }

  return {
    tokenRequired: true,
    allowedToken: 'test-token',
    entries: { 'default/chat': entry },
    routes: {
      'default/demo-model': {
        meta: { namespace: 'default', name: 'demo-model', revision: 'rev-route-1', source: { kind: 'api' } },
        entryId: 'chat',
        spec: {
          model: 'demo-model', operationId: 'openai.chat',
          targets: [{ pool: 'gpu-pool', weight: 100 }], l1Pipeline: {},
        },
      },
    },
    pools: { 'default/gpu-pool': crdPool },
    credentials: { 'default/upstream-key': credential },
    callerKeys: {},
    releases: {
      'rel-warming': {
        id: 'rel-warming',
        requestId: 'req-1',
        releaseGroup: 'default',
        baseRevision: 'base-1',
        candidateRevision: 'cand-2',
        planDigest: 'digest-2',
        state: 'Warming',
        members: [
          {
            instanceId: 'dp-1',
            sessionGeneration: 'sg-1',
            prepared: true,
            appliedRevision: 'base-1',
          },
          {
            instanceId: 'dp-2',
            sessionGeneration: 'sg-1',
            prepared: false,
          },
        ],
        issues: [
          {
            code: 'member_not_prepared',
            resource: 'dp-2',
            message: 'data-plane instance has not prepared the candidate plan',
          },
        ],
      },
      'rel-failed': {
        id: 'rel-failed',
        requestId: 'req-2',
        releaseGroup: 'default',
        baseRevision: 'base-1',
        candidateRevision: 'cand-3',
        planDigest: 'digest-3',
        state: 'Failed',
        issues: [
          {
            code: 'dependency_unsatisfied',
            fieldPath: 'spec.protocol.active',
            message: 'plugin openai-chat@v9 is not registered',
          },
        ],
      },
    },
    status: {
      releaseGroups: [
        {
          releaseGroup: 'default',
          desiredRevision: 'base-1',
          converged: false,
        },
      ],
    },
    snapshot: {
      version: 'base-1',
      redacted: true,
      resources: { note: 'secrets omitted' },
    },
    explainStub: {
      revision: 'base-1',
      stub: true,
      message: 'Explain is stubbed until I-03 full diagnostics are available.',
      trace: { stages: [], note: 'stub' },
    },
  }
}

function jsonResponse(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

function errorResponse(status: number, code: string, message: string): Response {
  const body: APIError = { code, message, status }
  return jsonResponse(status, body)
}

function key(ns: string, name: string): string {
  return `${ns}/${name}`
}

/**
 * Returns a fetch implementation backed by the Admin contract fixture.
 */
export function createAdminFixtureFetch(state: FixtureState = createDefaultFixtureState()): typeof fetch {
  const impl: typeof fetch = async (input, init) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url
    const method = (init?.method ?? 'GET').toUpperCase()
    const path = new URL(url, 'http://dashboard.local').pathname
    const auth = init?.headers
      ? new Headers(init.headers as HeadersInit).get('Authorization')
      : null
    const ifMatch = new Headers(init?.headers).get('If-Match') ?? ''

    if (state.tokenRequired) {
      if (!auth || !auth.startsWith('Bearer ')) {
        return errorResponse(401, ErrorCodes.Unauthorized, 'missing bearer token')
      }
      const token = auth.slice('Bearer '.length)
      if (token !== state.allowedToken) {
        return errorResponse(403, ErrorCodes.Forbidden, 'caller is not authorized for this Admin action')
      }
    }

    if (path === '/admin/v1/status' && method === 'GET') {
      return jsonResponse(200, state.status)
    }
    if (path === '/admin/v1/plugins' && method === 'GET') {
      return jsonResponse(200, {
        plugins: [
          { name: 'api-key', version: 'builtin', category: 'auth', runtime: 'builtin', key: 'api-key@builtin', stages: ['Authenticate'], publishable: true, state: 'executable' },
          { name: 'openai-chat', version: 'builtin', category: 'protocol', runtime: 'builtin', key: 'openai-chat@builtin', stages: ['Decode', 'EncodeUpstream'], publishable: true, state: 'executable' },
          { name: 'weighted', version: 'builtin', category: 'l1', runtime: 'builtin', key: 'weighted@builtin', stages: ['Select'], publishable: true, state: 'executable' },
          { name: 'healthy', version: 'builtin', category: 'l2', runtime: 'builtin', key: 'healthy@builtin', stages: ['Filter'], publishable: true, state: 'executable' },
          { name: 'access-log', version: 'builtin', category: 'observer', runtime: 'builtin', key: 'access-log@builtin', stages: ['ConsumeEvents'], publishable: true, state: 'executable' },
          { name: 'jwt', version: 'builtin', category: 'auth', runtime: 'builtin', key: 'jwt@builtin', stages: ['Authenticate'], publishable: false, state: 'registered', note: 'auth extension deferred until request-path verification' },
        ],
      })
    }
    if (path === '/admin/v1/snapshot' && method === 'GET') {
      return jsonResponse(200, {
        ...state.snapshot,
        resources: {
          entries: Object.values(state.entries),
          routes: Object.values(state.routes),
          pools: Object.values(state.pools),
          credentials: Object.values(state.credentials),
          callerKeys: Object.values(state.callerKeys ?? {}),
          plugins: [],
        },
      })
    }

    const callerKeyListMatch = path.match(/^\/admin\/v1\/namespaces\/([^/]+)\/caller-keys$/)
    if (callerKeyListMatch && method === 'GET') {
      const ns = decodeURIComponent(callerKeyListMatch[1])
      const items = Object.values(state.callerKeys ?? {}).filter((item) => item.meta.namespace === ns)
      return jsonResponse(200, { items })
    }

    const callerKeyMatch = path.match(/^\/admin\/v1\/namespaces\/([^/]+)\/caller-keys\/([^/]+)$/)
    if (callerKeyMatch) {
      const ns = decodeURIComponent(callerKeyMatch[1])
      const name = decodeURIComponent(callerKeyMatch[2])
      const k = key(ns, name)
      state.callerKeys ??= {}
      if (method === 'GET') {
        const item = state.callerKeys[k]
        return item ? jsonResponse(200, item) : errorResponse(404, ErrorCodes.NotFound, `caller key ${k} not found`)
      }
      if (method === 'PUT') {
        const existing = state.callerKeys[k]
        if (!existing && ifMatch) {
          return errorResponse(412, ErrorCodes.PreconditionMismatch, 'If-Match does not match')
        }
        if (existing && (!ifMatch || existing.meta.revision !== ifMatch)) {
          return errorResponse(412, ErrorCodes.PreconditionMismatch, 'If-Match does not match')
        }
        const write = JSON.parse(String(init?.body ?? '{}')) as CallerKeyWrite
        const resolvedSubject = write.subject === undefined ? existing?.spec.subject ?? name : write.subject.trim() || name
        const needSecret = !existing || Boolean(write.rotate) || Boolean(write.secret?.trim())
        const secret = needSecret ? (write.secret?.trim() || `ib-key-fixture-${name}-${Date.now()}`) : undefined
        const nextRev = existing ? String(Number(existing.meta.revision) + 1 || 2) : '1'
        const saved: CallerKey = {
          meta: {
            namespace: ns,
            name,
            uid: existing?.meta.uid ?? `ck-${name}`,
            revision: nextRev,
            source: { kind: 'admin', externalId: 'test-user' },
          },
          spec: {
            subject: resolvedSubject,
            attrs: write.attrs === undefined ? existing?.spec.attrs
              : Object.keys(write.attrs).length > 0 ? write.attrs : undefined,
            allowedModels: write.allowedModels === null ? undefined : write.allowedModels ?? existing?.spec.allowedModels,
            allowedEntries: write.allowedEntries === undefined ? existing?.spec.allowedEntries
              : write.allowedEntries.length > 0 ? write.allowedEntries : undefined,
            keyPrefix: secret ? `${secret.slice(0, 12)}…` : (existing?.spec.keyPrefix ?? 'ib-key-fixt…'),
            enabled: write.enabled ?? existing?.spec.enabled ?? true,
            expiresAt: write.expiresAt === undefined ? existing?.spec.expiresAt : write.expiresAt.trim() || undefined,
            description: write.description === undefined ? existing?.spec.description : write.description.trim() || undefined,
          },
        }
        state.callerKeys[k] = saved
        return jsonResponse(200, { ...saved, ...(secret ? { secret } : {}) })
      }
      if (method === 'DELETE') {
        const existing = state.callerKeys[k]
        if (!existing) return errorResponse(404, ErrorCodes.NotFound, `caller key ${k} not found`)
        if (!ifMatch || existing.meta.revision !== ifMatch) {
          return errorResponse(412, ErrorCodes.PreconditionMismatch, 'If-Match does not match')
        }
        delete state.callerKeys[k]
        return new Response(null, { status: 204 })
      }
    }
    if (path === '/admin/v1/diagnostics/explain' && method === 'POST') {
      return jsonResponse(200, state.explainStub)
    }
    if (path === '/admin/v1/releases/preview' && method === 'POST') {
      const preview: PreviewResponse = {
        plan: { revision: 'cand-preview' },
        issues: [],
        diff: {
          added: [],
          changed: ['entry/default/chat'],
          removed: [],
          summary: '1 declaration changed relative to base',
        },
      }
      return jsonResponse(200, preview)
    }
    if (path === '/admin/v1/releases' && method === 'POST') {
      const body = JSON.parse(String(init?.body)) as ReleaseRequest
      const release: Release = {
        id: body.requestId,
        requestId: body.requestId,
        releaseGroup: body.releaseGroup,
        baseRevision: body.baseRevision,
        candidateRevision: 'cand-new',
        planDigest: 'digest-new',
        state: 'Warming',
        members: state.releases['rel-warming']?.members,
        issues: state.releases['rel-warming']?.issues,
      }
      state.releases[release.id] = release
      return jsonResponse(202, release)
    }

    const releaseMatch = path.match(/^\/admin\/v1\/releases\/([^/]+)$/)
    if (releaseMatch && method === 'GET') {
      const id = decodeURIComponent(releaseMatch[1])
      const release = state.releases[id]
      if (!release) {
        return errorResponse(404, ErrorCodes.NotFound, `release ${id} not found`)
      }
      return jsonResponse(200, release)
    }

    const entryMatch = path.match(/^\/admin\/v1\/namespaces\/([^/]+)\/entries\/([^/]+)$/)
    if (entryMatch) {
      const ns = decodeURIComponent(entryMatch[1])
      const name = decodeURIComponent(entryMatch[2])
      const k = key(ns, name)
      if (method === 'GET') {
        const entry = state.entries[k]
        if (!entry) return errorResponse(404, ErrorCodes.NotFound, 'entry not found')
        return jsonResponse(200, entry)
      }
      if (method === 'PUT') {
        const existing = state.entries[k]
        const conflict = writePrecondition(existing, ifMatch)
        if (conflict) return conflict
        const body = JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown>
        const authMode = body.authMode === 'public' || body.authMode === 'trusted' ? body.authMode : undefined
        const { authMode: _ignored, ...specFields } = body
        const next: Entry = {
          meta: {
            namespace: ns,
            name,
            uid: existing?.meta.uid ?? `entry-${name}`,
            revision: existing ? bumpRevision(existing.meta.revision) : 'rev-1',
            source: existing?.meta.source ?? { kind: 'api' },
          },
          spec: specFields as unknown as Entry['spec'],
          ...(authMode ? { authMode } : {}),
        }
        state.entries[k] = next
        return jsonResponse(200, next)
      }
      if (method === 'DELETE') {
        const existing = state.entries[k]
        if (!existing) return errorResponse(404, ErrorCodes.NotFound, 'entry not found')
        delete state.entries[k]
        return new Response(null, { status: 204 })
      }
    }

    const routeMatch = path.match(/^\/admin\/v1\/namespaces\/([^/]+)\/entries\/([^/]+)\/routes\/([^/]+)$/)
    if (routeMatch) {
      const ns = decodeURIComponent(routeMatch[1])
      const entryId = decodeURIComponent(routeMatch[2])
      const name = decodeURIComponent(routeMatch[3])
      const k = key(ns, name)
      if (method === 'GET') {
        const route = state.routes[k]
        if (!route) return errorResponse(404, ErrorCodes.NotFound, 'route not found')
        return jsonResponse(200, route)
      }
      if (method === 'PUT') {
        const existing = state.routes[k]
        const conflict = writePrecondition(existing, ifMatch)
        if (conflict) return conflict
        const next: ModelRoute = {
          meta: {
            namespace: ns, name, revision: existing ? bumpRevision(existing.meta.revision) : 'rev-1',
            source: { kind: 'api' },
          },
          entryId,
          spec: JSON.parse(String(init?.body)) as ModelRouteSpec,
        }
        state.routes[k] = next
        return jsonResponse(200, next)
      }
      if (method === 'DELETE') {
        const existing = state.routes[k]
        if (!existing) return errorResponse(404, ErrorCodes.NotFound, 'route not found')
        delete state.routes[k]
        return new Response(null, { status: 204 })
      }
    }

    const poolMatch = path.match(/^\/admin\/v1\/namespaces\/([^/]+)\/pools\/([^/]+)$/)
    if (poolMatch) {
      const ns = decodeURIComponent(poolMatch[1])
      const name = decodeURIComponent(poolMatch[2])
      const k = key(ns, name)
      if (method === 'GET') {
        const pool = state.pools[k]
        if (!pool) return errorResponse(404, ErrorCodes.NotFound, 'pool not found')
        return jsonResponse(200, pool)
      }
      if (method === 'PUT') {
        const existing = state.pools[k]
        const conflict = writePrecondition(existing, ifMatch)
        if (conflict) return conflict
        const next: BackendPool = {
          meta: {
            namespace: ns, name, revision: existing ? bumpRevision(existing.meta.revision) : 'rev-1',
            source: { kind: 'api' },
          },
          spec: JSON.parse(String(init?.body)) as BackendPoolSpec,
        }
        state.pools[k] = next
        return jsonResponse(200, next)
      }
      if (method === 'DELETE') {
        const existing = state.pools[k]
        if (!existing) return errorResponse(404, ErrorCodes.NotFound, 'pool not found')
        delete state.pools[k]
        return new Response(null, { status: 204 })
      }
    }

    const credMatch = path.match(/^\/admin\/v1\/namespaces\/([^/]+)\/credentials\/([^/]+)$/)
    if (credMatch) {
      const ns = decodeURIComponent(credMatch[1])
      const name = decodeURIComponent(credMatch[2])
      const k = key(ns, name)
      if (method === 'GET') {
        const cred = state.credentials[k]
        if (!cred) return errorResponse(404, ErrorCodes.NotFound, 'credential not found')
        // Never return material — redacted metadata only.
        return jsonResponse(200, cred)
      }
      if (method === 'PUT') {
        const body = JSON.parse(String(init?.body ?? '{}')) as { material?: string; metadata?: Record<string, string> }
        try {
          if (!body.material || !atob(body.material)) throw new Error('Empty material')
        } catch {
          return errorResponse(400, ErrorCodes.InvalidArgument, 'Base64-encoded credential material is required')
        }
        // Material is accepted then discarded from fixture memory for reads.
        const existing = state.credentials[k]
        const conflict = writePrecondition(existing, ifMatch)
        if (conflict) return conflict
        const next: Credential = {
          meta: {
            namespace: ns,
            name,
            uid: existing?.meta.uid ?? `cred-${name}`,
            revision: existing ? bumpRevision(existing.meta.revision) : 'rev-1',
            source: existing?.meta.source ?? { kind: 'api' },
          },
          versions: [
            ...(existing?.versions ?? []),
            {
              version: `v${(existing?.versions.length ?? 0) + 1}`,
              status: 'active',
              maskedMetadata: { owner: '[redacted]' },
            },
          ],
        }
        state.credentials[k] = next
        return jsonResponse(200, next)
      }
    }

    return errorResponse(404, ErrorCodes.NotFound, `no fixture handler for ${method} ${path}`)
  }

  return impl
}

function writePrecondition(existing: { meta: { revision: string } } | undefined, ifMatch: string): Response | undefined {
  if ((existing?.meta.revision ?? '') === ifMatch) return undefined
  return errorResponse(412, ErrorCodes.PreconditionMismatch, 'If-Match does not match the stored revision')
}

function bumpRevision(rev: string): string {
  const m = rev.match(/(\d+)$/)
  if (!m) return `${rev}-2`
  return rev.slice(0, -m[1].length) + String(Number(m[1]) + 1)
}
