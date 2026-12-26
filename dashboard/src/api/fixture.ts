import { telemetryActions, type Capabilities, type Feature } from '../lib/capabilities'
import { parseConfigJson } from '../lib/configJson'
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
  RevocationRecord,
  Snapshot,
  Status,
  TelemetryCallerKeyStat,
  TelemetryOverview,
  TelemetryRequestLog,
  TelemetryTimeseriesPoint,
  TelemetryTopEntry,
} from './types'
import { ErrorCodes } from './types'
import { bucketMs, statusClassOf, windowDurationMs, type TelemetryWindow } from '../lib/telemetry'

/**
 * In-memory Admin contract fixture for Dashboard unit/component tests.
 * Mirrors the same paths and error codes as api/admin/v1.
 */
export interface FixtureState {
  capabilities?: Capabilities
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
  revocations?: RevocationRecord[]
  revocationWatermark?: number
  /**
   * Demo switch for built-in telemetry. Defaults to enabled so the static demo
   * shows Overview charts, Request Logs and Caller Key stats without a backend.
   * Tests that need the disabled degradation can inject this through fixtureState
   * (no environment variable or VITE_USE_FIXTURE toggle involved).
   */
  telemetryEnabled?: boolean
  telemetryOverview?: TelemetryOverview
  telemetryLogs?: TelemetryRequestLog[]
  callerKeyStats?: TelemetryCallerKeyStat[]
}

export interface FixtureStateOptions {
  telemetryEnabled?: boolean
}

export function createDefaultFixtureState(opts: FixtureStateOptions = {}): FixtureState {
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
    telemetryEnabled: opts.telemetryEnabled ?? true,
  }
}

/** Explicit injection control for tests that need the telemetry-disabled path. */
export function setFixtureTelemetryEnabled(state: FixtureState, enabled: boolean): void {
  state.telemetryEnabled = enabled
}

export const DEMO_TELEMETRY_CALLER_KEY_STATS: TelemetryCallerKeyStat[] = [
  { subject: 'demo-app', requests: 842, errors: 12, totalTokens: 128_400, lastSeenAt: '2026-12-12T09:41:00Z' },
  { subject: 'batch-runner', requests: 318, errors: 5, totalTokens: 61_200, lastSeenAt: '2026-12-12T08:12:00Z' },
  { subject: 'ci-check', requests: 46, errors: 3, totalTokens: 8_900, lastSeenAt: '2026-12-11T22:05:00Z' },
]

/** Deterministic static demo logs covering all four authoritative usage states and failover. */
export function createDemoTelemetryLogs(now = Date.now()): TelemetryRequestLog[] {
  const base: Omit<TelemetryRequestLog, 'id' | 'tsUnixMs' | 'requestId'> = {
    releaseGroup: 'default',
    instanceId: 'dp-1',
    namespace: 'default',
    entryId: 'chat',
    listener: 'http',
    routeKey: 'demo-model',
    operationId: 'openai.chat',
    poolId: 'gpu-pool',
    endpointId: 'gpu-pool/ep-1',
    subject: 'demo-app',
    statusCode: 200,
    result: 'completed',
    attempts: 1,
    stream: true,
    durationMs: 840,
    ttftMs: 120,
    usageAvailability: 'reported',
    usageSemantics: 'cumulative',
    inputTokens: 12,
    outputTokens: 48,
    totalTokens: 60,
  }
  const rows: Array<Partial<TelemetryRequestLog> & Pick<TelemetryRequestLog, 'id' | 'tsUnixMs' | 'requestId'>> = [
    { id: 106, tsUnixMs: now - 2 * 60_000, requestId: 'req-demo-0106' },
    {
      id: 105, tsUnixMs: now - 5 * 60_000, requestId: 'req-demo-0105',
      routeKey: 'demo-model', operationId: 'openai.responses', subject: 'batch-runner',
      statusCode: 200, usageAvailability: 'partial', usageSemantics: 'cumulative',
      inputTokens: 30, outputTokens: null, totalTokens: null, ttftMs: 210, durationMs: 1120,
    },
    {
      id: 104, tsUnixMs: now - 9 * 60_000, requestId: 'req-demo-0104',
      routeKey: 'demo-model', operationId: 'anthropic.messages', subject: 'ci-check',
      statusCode: 200, usageAvailability: 'not_applicable', usageSemantics: '',
      inputTokens: null, outputTokens: null, totalTokens: null, ttftMs: 0, durationMs: 380,
      stream: false,
    },
    {
      id: 103, tsUnixMs: now - 14 * 60_000, requestId: 'req-demo-0103',
      routeKey: '', operationId: 'openai.chat', subject: '', poolId: '', endpointId: '',
      statusCode: 401, result: 'failed', failureKind: 'unauthorized',
      usageAvailability: 'missing', usageSemantics: '',
      inputTokens: null, outputTokens: null, totalTokens: null,
      ttftMs: 0, durationMs: 18, stream: false,
    },
    {
      id: 102, tsUnixMs: now - 21 * 60_000, requestId: 'req-demo-0102',
      routeKey: 'demo-model', operationId: 'openai.chat', subject: 'demo-app',
      poolId: 'gpu-pool', endpointId: 'gpu-pool/ep-2',
      statusCode: 503, result: 'failed', failureKind: 'upstream_unavailable', attempts: 3,
      attemptFailures: JSON.stringify([
        { poolId: 'gpu-pool', failureKind: 'upstream_unavailable' },
        { poolId: 'gpu-pool', failureKind: 'timeout' },
      ]),
      attemptsSummary: {
        failureCount: 2,
        failureKinds: ['upstream_unavailable', 'timeout'],
      },
      usageAvailability: 'missing', usageSemantics: '',
      inputTokens: null, outputTokens: null, totalTokens: null,
      ttftMs: 0, durationMs: 3020, stream: false,
    },
    {
      id: 101, tsUnixMs: now - 28 * 60_000, requestId: 'req-demo-0101',
      routeKey: 'demo-model', subject: 'batch-runner', poolId: 'external-openai',
      endpointId: '', usageSemantics: 'incremental',
      inputTokens: 128, outputTokens: 256, totalTokens: 384,
      ttftMs: 340, durationMs: 1610,
    },
  ]
  return rows.map((row) => ({ ...base, ...row }))
}

function demoWindowFor(spanMs: number): TelemetryWindow {
  const candidates: TelemetryWindow[] = ['1h', '6h', '24h', '7d', '30d']
  return candidates.find((window) => spanMs <= windowDurationMs(window) * 1.05) ?? '30d'
}

/** Static demo overview with auto-bucketed series, percentiles for short windows, and Top-N rows. */
export function createDemoTelemetryOverview(query: {
  from?: string
  to?: string
  namespace?: string
} = {}, now = Date.now()): TelemetryOverview {
  const toMs = query.to ? Date.parse(query.to) : now
  const fromMs = query.from ? Date.parse(query.from) : now - windowDurationMs('24h')
  const end = Number.isFinite(toMs) ? toMs : now
  const start = Number.isFinite(fromMs) && fromMs < end ? fromMs : end - windowDurationMs('24h')
  const span = end - start
  const window = demoWindowFor(span)
  const step = bucketMs(window)
  const count = Math.min(120, Math.max(1, Math.round(span / step)))
  const wave = (index: number, phase: number) => 0.55 + 0.45 * Math.abs(Math.sin(index * 0.37 + phase))
  const timeseries: TelemetryTimeseriesPoint[] = Array.from({ length: count }, (_, index) => {
    const requests = Math.round(48 * wave(index, 0) + (index % 7) * 3)
    return {
      ts: start + index * step,
      requests,
      errors: Math.max(0, Math.round(requests * 0.04 * wave(index, 1.3))),
      inputTokens: Math.round(requests * 42 * wave(index, 0.6)),
      outputTokens: Math.round(requests * 96 * wave(index, 1.9)),
      avgLatencyMs: Math.round(420 + 180 * wave(index, 2.1)),
      avgTtftMs: Math.round(110 + 60 * wave(index, 0.9)),
    }
  })
  const totalRequests = timeseries.reduce((sum, point) => sum + (point.requests ?? 0), 0)
  const errors = timeseries.reduce((sum, point) => sum + (point.errors ?? 0), 0)
  const inputTokens = timeseries.reduce((sum, point) => sum + (point.inputTokens ?? 0), 0)
  const outputTokens = timeseries.reduce((sum, point) => sum + (point.outputTokens ?? 0), 0)
  const top = (entries: Array<[string, number, number, number, number]>, field: 'routeKey' | 'subject' | 'poolId'): TelemetryTopEntry[] =>
    entries.map(([name, requests, entryErrors, tokens, avgLatencyMs]) => ({
      key: name,
      name,
      ...(field === 'routeKey' ? { routeKey: name } : field === 'subject' ? { subject: name } : { poolId: name }),
      requests, errors: entryErrors, totalTokens: tokens, avgLatencyMs,
    }))
  return {
    summary: {
      totalRequests,
      successRequests: totalRequests - errors,
      error4xx: Math.round(errors * 0.6),
      error5xx: errors - Math.round(errors * 0.6),
      inputTokens,
      outputTokens,
      totalTokens: inputTokens + outputTokens,
      reportedUsageCount: Math.round(totalRequests * 0.82),
      missingUsageCount: Math.round(totalRequests * 0.18),
      avgLatencyMs: 512,
      avgTtftMs: 138,
    },
    ...(window === '1h' || window === '6h' || window === '24h'
      ? { latency: { sampleSize: Math.min(10_000, totalRequests), p50LatencyMs: 470, p95LatencyMs: 1580, p50TtftMs: 118, p95TtftMs: 402, exact: true } }
      : {}),
    timeseries,
    topModels: top([
      ['demo-model', Math.round(totalRequests * 0.62), 21, inputTokens, 480],
      ['mock-gpt', Math.round(totalRequests * 0.24), 8, 42_100, 610],
      ['qwen-chat', Math.round(totalRequests * 0.14), 4, 18_900, 720],
    ], 'routeKey'),
    topSubjects: top([
      ['demo-app', Math.round(totalRequests * 0.58), 12, 128_400, 490],
      ['batch-runner', Math.round(totalRequests * 0.29), 5, 61_200, 550],
      ['ci-check', Math.round(totalRequests * 0.13), 3, 8_900, 810],
    ], 'subject'),
    topPools: top([
      ['gpu-pool', Math.round(totalRequests * 0.7), 14, 96_300, 470],
      ['external-openai', Math.round(totalRequests * 0.3), 9, 61_700, 640],
    ], 'poolId'),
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
        return errorResponse(401, ErrorCodes.Unauthorized, 'caller is not authorized for this Admin action')
      }
    }

    if (path === '/admin/v1/capabilities' && method === 'GET') {
      return jsonResponse(200, state.capabilities ?? fixtureCapabilities(state.telemetryEnabled !== false))
    }
    if (path === '/admin/v1/status' && method === 'GET') {
      return jsonResponse(200, state.status)
    }
    if (path === '/admin/v1/plugins' && method === 'GET') {
      return jsonResponse(200, {
        plugins: [
          { name: 'api-key', version: 'builtin', category: 'auth', runtime: 'builtin', key: 'api-key@builtin', displayName: 'API key', description: 'Validate caller API keys against entry configuration.', stages: ['Authenticate'], publishable: true, state: 'executable' },
          { name: 'openai-chat', version: 'builtin', category: 'protocol', runtime: 'builtin', key: 'openai-chat@builtin', displayName: 'OpenAI chat', description: 'Decode and encode OpenAI-compatible chat completions.', stages: ['Decode', 'EncodeUpstream'], publishable: true, state: 'executable' },
          { name: 'weighted', version: 'builtin', category: 'l1', runtime: 'builtin', key: 'weighted@builtin', displayName: 'Weighted pool select', stages: ['Select'], publishable: true, state: 'executable' },
          { name: 'healthy', version: 'builtin', category: 'l2', runtime: 'builtin', key: 'healthy@builtin', displayName: 'Healthy endpoints', stages: ['Filter'], publishable: true, state: 'executable' },
          { name: 'prefix-cache', version: 'builtin', category: 'l2', runtime: 'builtin', key: 'prefix-cache@builtin', displayName: 'Prefix cache score', stages: ['Score'], publishable: true, state: 'executable', configSchema: { type: 'object', properties: { optional: { type: 'boolean', description: 'Treat cache affinity as a soft preference only.' } } } },
          { name: 'access-log', version: 'builtin', category: 'observer', runtime: 'builtin', key: 'access-log@builtin', displayName: 'Access log', stages: ['ConsumeEvents'], publishable: true, state: 'executable' },
          { name: 'jwt', version: 'builtin', category: 'auth', runtime: 'builtin', key: 'jwt@builtin', stages: ['Authenticate'], publishable: false, state: 'registered', note: 'auth extension deferred until request-path verification' },
        ],
      })
    }
    const telemetryOn = state.telemetryEnabled !== false
    const query = new URL(url, 'http://dashboard.local').searchParams
    if (path === '/admin/v1/telemetry/status' && method === 'GET') {
      return jsonResponse(200, telemetryOn
        ? { enabled: true, driver: 'sqlite' }
        : { enabled: false, reason: 'telemetry_disabled' })
    }
    if (path === '/admin/v1/telemetry/overview' && method === 'GET') {
      if (!telemetryOn) return errorResponse(503, ErrorCodes.Unavailable, 'built-in telemetry is not enabled')
      const overview = state.telemetryOverview ?? createDemoTelemetryOverview({
        from: query.get('from') ?? undefined,
        to: query.get('to') ?? undefined,
        namespace: query.get('namespace') ?? undefined,
      })
      return jsonResponse(200, overview)
    }
    if (path === '/admin/v1/telemetry/logs' && method === 'GET') {
      if (!telemetryOn) return errorResponse(503, ErrorCodes.Unavailable, 'built-in telemetry is not enabled')
      state.telemetryLogs ??= createDemoTelemetryLogs()
      const cursor = Math.max(0, Number(query.get('cursor') ?? 0) || 0)
      // Admin uses an id-based keyset cursor (id < cursor, ORDER BY id DESC).
      const rows = state.telemetryLogs
        .filter((row) => (cursor === 0 || row.id < cursor) && filterDemoLog(row, query))
        .sort((a, b) => b.id - a.id)
      const limit = Math.min(200, Math.max(1, Number(query.get('limit') ?? 50) || 50))
      const items = rows.slice(0, limit)
      const next = rows.length > limit ? items[items.length - 1]?.id : undefined
      return jsonResponse(200, { items, ...(next != null ? { nextCursor: next } : {}) })
    }
    if (path === '/admin/v1/telemetry/caller-keys/stats' && method === 'GET') {
      const statsWindow = query.get('window') || '24h'
      if (!telemetryOn) return jsonResponse(200, { window: statsWindow, items: [] })
      const stats = state.callerKeyStats ?? DEMO_TELEMETRY_CALLER_KEY_STATS
      return jsonResponse(200, { window: statsWindow, items: stats })
    }
    if (path === '/admin/v1/revocations' && method === 'GET') {
      return jsonResponse(200, {
        releaseGroup: 'default',
        watermark: state.revocationWatermark ?? 0,
        records: [...(state.revocations ?? [])].sort((a, b) => b.watermark - a.watermark),
      })
    }
    if (path === '/admin/v1/revocations' && method === 'POST') {
      const body = JSON.parse(String(init?.body ?? '{}')) as {
        versionId?: string
        kind?: string
        cancelInFlight?: boolean
        reason?: string
      }
      const now = new Date().toISOString()
      const record: RevocationRecord = {
        versionId: String(body.versionId ?? ''),
        kind: String(body.kind ?? 'credential'),
        cancelInFlight: Boolean(body.cancelInFlight),
        watermark: (state.revocationWatermark = (state.revocationWatermark ?? 0) + 1),
        revokedAt: now,
        createdAt: now,
        // Fixture has no authenticated grant; the real Admin API takes this
        // from the authorized token subject and ignores any body value.
        createdBy: 'demo-operator',
        ...(body.reason ? { reason: String(body.reason).slice(0, 512) } : {}),
      }
      state.revocations = [...(state.revocations ?? []), record]
      return jsonResponse(202, { id: `rev-${record.watermark}`, watermark: String(record.watermark) })
    }
    const probeMatch = path.match(/^\/admin\/v1\/namespaces\/([^/]+)\/diagnostics\/probe-upstream$/)
    if (probeMatch && method === 'POST') {
      return jsonResponse(200, {
        ok: true,
        probeOrigin: 'control-plane',
        statusCode: 200,
        latencyMs: 42,
        modelCount: 1,
        models: ['demo-model'],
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
    if (path === '/admin/v1/releases' && method === 'GET') {
      const group = new URL(url, 'http://dashboard.local').searchParams.get('releaseGroup') ?? 'default'
      const committed = state.status.releaseGroups?.[0]?.desiredRevision ?? state.status.committedRevision ?? ''
      return jsonResponse(200, {
        releaseGroup: group,
        items: committed ? [{
          id: `rel-demo-${committed.slice(0, 8)}`,
          releaseGroup: group,
          baseRevision: '',
          candidateRevision: committed,
          planDigest: 'sha256:demo',
          state: 'Converged',
          committedAt: new Date().toISOString(),
        }] : [],
      })
    }
    if (path === '/admin/v1/releases/preview' && method === 'POST') {
      const preview: PreviewResponse = {
        previewRef: 'fixture-preview',
        issues: [],
        diff: {
          candidateRevision: 'cand-new',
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
        const body = parseConfigJson(String(init?.body ?? '{}')) as Record<string, unknown>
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
          spec: parseConfigJson(String(init?.body)) as ModelRouteSpec,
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
          spec: parseConfigJson(String(init?.body)) as BackendPoolSpec,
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

function filterDemoLog(row: TelemetryRequestLog, query: URLSearchParams): boolean {
  const from = query.get('from')
  const to = query.get('to')
  if (from) {
    const parsed = Date.parse(from)
    if (Number.isFinite(parsed) && row.tsUnixMs < parsed) return false
  }
  if (to) {
    const parsed = Date.parse(to)
    if (Number.isFinite(parsed) && row.tsUnixMs > parsed) return false
  }
  const exact: Array<[string, string | undefined]> = [
    ['namespace', row.namespace],
    ['routeKey', row.routeKey],
    ['poolId', row.poolId],
    ['subject', row.subject],
    ['operationId', row.operationId],
    ['requestId', row.requestId],
    ['releaseGroup', row.releaseGroup],
  ]
  for (const [key, value] of exact) {
    const expected = query.get(key)
    if (expected && expected !== value) return false
  }
  const statusClass = query.get('statusClass')
  if (statusClass && statusClassOf(row.statusCode) !== statusClass) return false
  return true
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

export function fixtureCapabilities(enabled = true): Capabilities {
  const features: Record<string, Feature> = {}
  const actions = [
    'status.read', 'snapshot.read', 'catalog.read', 'diagnostics.explain', 'diagnostics.probe',
    'releases.preview', 'releases.create', 'releases.read', 'release.rollback', 'revocations.read', 'revocations.create',
    ...['entries', 'pools', 'routes', 'credentials', 'plugins', 'callerKeys'].flatMap((kind) =>
      ['read', 'write', 'delete'].map((verb) => `${kind}.${verb}`)),
    ...Object.keys(telemetryActions),
  ]
  for (const key of actions) {
    const query = key.startsWith('telemetry.')
    const on = query ? enabled : null
    features[key] = {
      actions: [telemetryActions[key as keyof typeof telemetryActions] ?? key],
      allNamespaces: true, allReleaseGroups: true, namespaces: [], releaseGroups: [],
      filters: !query ? [] : key === 'telemetry.callerKeyStats' ? ['namespace', 'releaseGroup', 'window']
        : ['namespace', 'releaseGroup', 'from', 'to', ...(key === 'telemetry.logs'
          ? ['operationId', 'routeKey', 'poolId', 'subject', 'statusClass', 'requestId', 'cursor', 'limit'] : [])],
      supported: key !== 'observer.export', enabled: on, applied: null, queryable: on,
      sourceVersion: on ? 'builtin/admin/v1' : null, coverage: null, watermark: null, dropped: null,
      reason: key === 'observer.export' ? 'unsupported' : on === false ? 'telemetry_disabled' : 'evidence_unavailable',
    }
  }
  return { asOf: new Date().toISOString(), expiresAt: new Date(Date.now() + 30_000).toISOString(), features }
}
