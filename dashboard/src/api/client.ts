import type { ExecutionPage, ExecutionScope, PluginImpact, PluginVersion } from './types'

import { gatewayExplain, gatewayRelease, gatewayStatus } from './projections'
import { actionIssue, current, denied, expired, grantKey, scopedReadIssue, type Capabilities } from '../lib/capabilities'
import { parseConfigJson } from '../lib/configJson'
import type {
  APIError,
  BackendPool,
  BackendPoolSpec,
  BuiltinPluginInfo,
  CallerKey,
  CallerKeyWrite,
  CallerKeyWriteResponse,
  Credential,
  CredentialWrite,
  Entry,
  EntrySpec,
  ExplainRequest,
  ExplainResponse,
  ProbeUpstreamRequest,
  ProbeUpstreamResponse,
  ReleaseHistoryList,
  Revocation,
  RevocationList,
  RevocationRequest,
  TelemetryCallerKeyStats,
  TelemetryLogPage,
  TelemetryOverview,
  TelemetryStatus,
  ModelRoute,
  ModelRouteSpec,
  PreviewRequest,
  PreviewResponse,
  Release,
  ReleaseRequest,
  Snapshot,
  Status,
} from './types'
import { ErrorCodes } from './types'

function pluginPath(ns: string, name: string, version: string) {
  if (![ns, name, version].every(value => /^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$/.test(value))) throw Error('Invalid plugin identity')
  return `/admin/v1/namespaces/${enc(ns)}/plugins/${enc(name)}/versions/${enc(version)}`
}

export class AdminAPIError extends Error {
  readonly api: APIError

  constructor(api: APIError) {
    super(api.message)
    this.name = 'AdminAPIError'
    this.api = api
  }

  get code(): string {
    return this.api.code
  }

  get status(): number {
    return this.api.status
  }
}

export interface AdminClientOptions {
  /** Base URL for Admin API; empty string uses same-origin (Vite proxy). */
  baseUrl?: string
  /** Bearer token. Kept in memory only — never written to localStorage/sessionStorage. */
  getToken?: () => string | undefined
  fetchImpl?: typeof fetch
}

function isAPIErrorBody(value: unknown): value is APIError {
  if (!value || typeof value !== 'object') return false
  const v = value as Record<string, unknown>
  return typeof v.code === 'string' && typeof v.message === 'string' && typeof v.status === 'number'
}

/**
 * Typed Admin HTTP client aligned with api/admin/v1/openapi.yaml.
 * Authorization is always re-checked by the Admin server; the client only carries the caller token.
 */
export class AdminClient {
  private readonly baseUrl: string
  private readonly getToken?: () => string | undefined
  private readonly fetchImpl: typeof fetch

  constructor(opts: AdminClientOptions = {}) {
    this.baseUrl = (opts.baseUrl ?? '').replace(/\/$/, '')
    this.getToken = opts.getToken
    this.fetchImpl = opts.fetchImpl ?? fetch.bind(globalThis)
  }

  private access?: Capabilities
  private invalidated?: () => void
  private active?: () => boolean
  private grantsChanged?: () => void

  forSession(access: Capabilities, invalidated: () => void, active: () => boolean, grantsChanged?: () => void) {
    const scoped = new AdminClient({ baseUrl: this.baseUrl, getToken: this.getToken, fetchImpl: this.fetchImpl })
    scoped.access = access
    scoped.active = active
    scoped.grantsChanged = grantsChanged
    scoped.invalidated = invalidated
    return scoped
  }

  renew(access: Capabilities) {
    this.access = access
  }

  can(action: string, namespace?: string, group?: string): boolean {
    return !this.access || !actionIssue(this.access, action, namespace, group)
  }

  canReadScoped(action: string, namespace?: string, group?: string) {
    return !this.access || !scopedReadIssue(this.access, action, namespace, group)
  }

  // Check the session grant again before a side effect. Admin still enforces each request.
  private async requireAction(action: string, namespace?: string, group?: string) {
    if (!this.access) return
    if (!this.can(action, namespace, group) || actionIssue(await this.getCapabilities(), action, namespace, group)) {
      throw new AdminAPIError({ code: 'forbidden', status: 403, message: denied })
    }
  }

  async getCapabilities(): Promise<Capabilities> {
    const view = await this.request<Capabilities>('GET', '/admin/v1/capabilities')
    if (this.active?.() === false) throw new AdminAPIError({ code: 'expired', status: 409, message: expired })
    if (this.access && this.grantsChanged && (!current(view) || grantKey(this.access) !== grantKey(view))) {
      this.grantsChanged()
      throw new AdminAPIError({ code: 'forbidden', status: 403, message: denied })
    }
    if (!current(view)) throw new AdminAPIError({ code: 'expired', status: 409, message: expired })
    return view
  }

  async getStatus(group?: string): Promise<Status> {
    if (group) {
      if (group === '.' || group === '..' || !this.canReadScoped('status.read', undefined, group)) throw new AdminAPIError({ code: 'forbidden', status: 403, message: denied })
      const result = await this.request<Status>('GET', `/admin/v1/release-groups/${enc(group)}/status`)
      if (result.releaseGroup !== group) throw Error('Release group mismatch')
      return gatewayStatus({ releaseGroup: group, committedRevision: result.committedRevision, converged: result.converged })
    }
    return gatewayStatus(await this.request<Status>('GET', '/admin/v1/status'))
  }

  async checkSession(): Promise<boolean> {
    try {
      const res = await this.fetchImpl(`${this.baseUrl}/admin/v1/session`, {
        method: 'GET',
        credentials: 'same-origin',
        headers: { Accept: 'application/json', 'X-InferBraid-UI': '1' },
      })
      return res.ok
    } catch {
      return false
    }
  }

  async createSession(token: string): Promise<'cookie' | 'unsupported'> {
    const res = await this.fetchImpl(`${this.baseUrl}/admin/v1/session`, {
      method: 'POST',
      credentials: 'same-origin',
      headers: {
        Accept: 'application/json',
        'Content-Type': 'application/json',
        'X-InferBraid-UI': '1',
      },
      body: JSON.stringify({ token }),
    })
    if (res.ok) return 'cookie'
    if (res.status === 404 || res.status === 405) return 'unsupported'
    if (res.status === 401 || res.status === 403) {
      throw new AdminAPIError(await readError(res, res.status === 401 ? ErrorCodes.Unauthorized : ErrorCodes.Forbidden))
    }
    throw new AdminAPIError({ ...await readError(res, mapStatusCode(res.status)), status: res.status })
  }

  async deleteSession(): Promise<void> {
    try {
      await this.fetchImpl(`${this.baseUrl}/admin/v1/session`, {
        method: 'DELETE',
        credentials: 'same-origin',
        headers: { Accept: 'application/json', 'X-InferBraid-UI': '1' },
      })
    } catch {
      // Ignore network errors on sign-out.
    }
  }

  async getSnapshot(): Promise<Snapshot> {
    return this.request<Snapshot>('GET', '/admin/v1/snapshot')
  }

  async listBuiltinPlugins(): Promise<BuiltinPluginInfo[]> {
    const res = await this.request<{ plugins?: BuiltinPluginInfo[] }>('GET', '/admin/v1/plugins', { preserveConfig: true })
    if (!Array.isArray(res.plugins) || res.plugins.some((plugin) => !plugin?.name)) {
      throw new Error('Invalid plugin catalog')
    }
    return res.plugins
  }

  async executions(scope: ExecutionScope): Promise<ExecutionPage> {
    const { namespace, releaseGroup, requestId, attemptId } = scope
    if (!namespace || !releaseGroup || !requestId) throw Error('Missing execution scope')
    await this.requireAction('telemetry.executions', namespace, releaseGroup)
    const query = new URLSearchParams({ namespace, releaseGroup, requestId })
    if (attemptId) query.set('attemptId', attemptId)
    return this.request('GET', '/admin/v1/telemetry/executions?' + query)
  }

  async getPluginVersion(ns: string, name: string, version: string, group?: string): Promise<PluginVersion> {
    await this.requireAction('plugins.read', ns, group)
    return this.request('GET', pluginPath(ns, name, version))
  }

  async pluginImpact(ns: string, name: string, version: string, releaseGroup: string): Promise<PluginImpact> {
    if (!releaseGroup) throw Error('Missing release group')
    await this.requireAction('plugins.read', ns, releaseGroup)
    return this.request('GET', pluginPath(ns, name, version) + '/impact?' + new URLSearchParams({ releaseGroup }))
  }

  async putPluginVersion(ns: string, name: string, spec: PluginVersion['spec'], ifMatch?: string, group?: string): Promise<PluginVersion> {
    await this.requireAction('plugins.write', ns, group)
    return this.request('PUT', pluginPath(ns, name, spec.version), { body: spec, ifMatch })
  }

  async deletePluginVersion(ns: string, name: string, version: string, ifMatch: string, group?: string) {
    if (!ifMatch) throw Error('Missing revision')
    await this.requireAction('plugins.delete', ns, group)
    await this.request<void>('DELETE', pluginPath(ns, name, version), { ifMatch, expectEmpty: true })
  }

  async getEntry(ns: string, id: string): Promise<Entry> {
    return this.request<Entry>('GET', `/admin/v1/namespaces/${enc(ns)}/entries/${enc(id)}`, { preserveConfig: true })
  }

  async putEntry(ns: string, id: string, spec: EntrySpec & { authMode?: 'public' | 'trusted' }, ifMatch?: string): Promise<Entry> {
    await this.requireAction('entries.write', ns)
    return this.request<Entry>('PUT', `/admin/v1/namespaces/${enc(ns)}/entries/${enc(id)}`, {
      preserveConfig: true,
      body: spec,
      ifMatch,
    })
  }

  async deleteEntry(ns: string, id: string, ifMatch?: string): Promise<void> {
    await this.requireAction('entries.delete', ns)
    await this.request<void>('DELETE', `/admin/v1/namespaces/${enc(ns)}/entries/${enc(id)}`, {
      ifMatch,
      expectEmpty: true,
    })
  }

  async getRoute(ns: string, entryId: string, name: string): Promise<ModelRoute> {
    return this.request<ModelRoute>('GET', `/admin/v1/namespaces/${enc(ns)}/entries/${enc(entryId)}/routes/${enc(name)}`, { preserveConfig: true })
  }

  async putRoute(ns: string, entryId: string, name: string, spec: ModelRouteSpec, ifMatch?: string): Promise<ModelRoute> {
    await this.requireAction('routes.write', ns)
    return this.request<ModelRoute>('PUT', `/admin/v1/namespaces/${enc(ns)}/entries/${enc(entryId)}/routes/${enc(name)}`, {
      preserveConfig: true,
      body: spec,
      ifMatch,
    })
  }

  async deleteRoute(ns: string, entryId: string, name: string, ifMatch?: string): Promise<void> {
    await this.requireAction('routes.delete', ns)
    await this.request<void>('DELETE', `/admin/v1/namespaces/${enc(ns)}/entries/${enc(entryId)}/routes/${enc(name)}`, {
      ifMatch,
      expectEmpty: true,
    })
  }

  async getPool(ns: string, name: string): Promise<BackendPool> {
    return this.request<BackendPool>('GET', `/admin/v1/namespaces/${enc(ns)}/pools/${enc(name)}`, { preserveConfig: true })
  }

  async putPool(ns: string, name: string, spec: BackendPoolSpec, ifMatch?: string): Promise<BackendPool> {
    await this.requireAction('pools.write', ns)
    return this.request<BackendPool>('PUT', `/admin/v1/namespaces/${enc(ns)}/pools/${enc(name)}`, {
      preserveConfig: true,
      body: spec,
      ifMatch,
    })
  }

  async deletePool(ns: string, name: string, ifMatch?: string): Promise<void> {
    await this.requireAction('pools.delete', ns)
    await this.request<void>('DELETE', `/admin/v1/namespaces/${enc(ns)}/pools/${enc(name)}`, {
      ifMatch,
      expectEmpty: true,
    })
  }

  async getCredential(ns: string, name: string): Promise<Credential> {
    return this.request<Credential>('GET', `/admin/v1/namespaces/${enc(ns)}/credentials/${enc(name)}`)
  }

  async putCredential(
    ns: string,
    name: string,
    write: CredentialWrite,
    ifMatch?: string,
  ): Promise<Credential> {
    await this.requireAction('credentials.write', ns)
    return this.request<Credential>('PUT', `/admin/v1/namespaces/${enc(ns)}/credentials/${enc(name)}`, {
      body: { ...write, material: encodeMaterial(write.material) },
      ifMatch,
    })
  }

  async deleteCredential(ns: string, name: string, ifMatch?: string): Promise<void> {
    await this.requireAction('credentials.delete', ns)
    await this.request<void>('DELETE', `/admin/v1/namespaces/${enc(ns)}/credentials/${enc(name)}`, {
      ifMatch,
      expectEmpty: true,
    })
  }

  async listCallerKeys(ns: string): Promise<CallerKey[]> {
    const res = await this.request<{ items: CallerKey[] }>('GET', `/admin/v1/namespaces/${enc(ns)}/caller-keys`)
    return res.items ?? []
  }

  async getCallerKey(ns: string, name: string): Promise<CallerKey> {
    return this.request<CallerKey>('GET', `/admin/v1/namespaces/${enc(ns)}/caller-keys/${enc(name)}`)
  }

  async putCallerKey(
    ns: string,
    name: string,
    write: CallerKeyWrite,
    ifMatch?: string,
  ): Promise<CallerKeyWriteResponse> {
    await this.requireAction('callerKeys.write', ns)
    return this.request<CallerKeyWriteResponse>('PUT', `/admin/v1/namespaces/${enc(ns)}/caller-keys/${enc(name)}`, {
      body: write,
      ifMatch,
    })
  }

  async deleteCallerKey(ns: string, name: string, ifMatch?: string): Promise<void> {
    await this.requireAction('callerKeys.delete', ns)
    await this.request<void>('DELETE', `/admin/v1/namespaces/${enc(ns)}/caller-keys/${enc(name)}`, {
      ifMatch,
      expectEmpty: true,
    })
  }

  async previewRelease(req: PreviewRequest): Promise<PreviewResponse> {
    await this.requireAction('releases.preview', undefined, req.releaseGroup)
    return this.request<PreviewResponse>('POST', '/admin/v1/releases/preview', { body: req })
  }

  async createRelease(req: ReleaseRequest): Promise<Release> {
    await this.requireAction('releases.create', undefined, req.releaseGroup)
    return gatewayRelease(await this.request<Release>('POST', '/admin/v1/releases', { body: req, acceptStatuses: [202, 200] }))
  }

  async getReleaseRequest(releaseGroup: string, requestId: string): Promise<Release> {
    const query = new URLSearchParams({ releaseGroup, requestId })
    return this.request<Release>('GET', `/admin/v1/release-requests?${query}`)
  }

  async getRelease(id: string): Promise<Release> {
    return gatewayRelease(await this.request<Release>('GET', `/admin/v1/releases/${enc(id)}`))
  }

  /**
   * Explain is stubbed until I-03 wires full diagnostics. The client still calls the Admin path;
   * fixture/backends may return a stub payload.
   */
  async explain(req: ExplainRequest): Promise<ExplainResponse> {
    await this.requireAction('diagnostics.explain')
    return gatewayExplain(await this.request<ExplainResponse>('POST', '/admin/v1/diagnostics/explain', { body: req }))
  }

  async probeUpstream(namespace: string, req: ProbeUpstreamRequest): Promise<ProbeUpstreamResponse> {
    await this.requireAction('diagnostics.probe', namespace)
    const result = await this.request<ProbeUpstreamResponse>(
      'POST',
      `/admin/v1/namespaces/${enc(namespace)}/diagnostics/probe-upstream`,
      { body: req },
    )
    const { ok, statusCode, latencyMs, models, modelCount, truncated, errorCode } = result
    const known = ['invalid_probe_path', 'invalid_endpoint', 'invalid_request', 'credential_unavailable',
      'response_read_failed', 'target_address_denied', 'control_plane_network_unreachable', 'upstream_probe_failed']
    return { ok, statusCode, latencyMs, models, modelCount, truncated,
      probeOrigin: result.probeOrigin === 'control-plane' ? 'control-plane' : 'unknown',
      errorCode: errorCode && known.includes(errorCode) ? errorCode : undefined }
  }

  async getTelemetryStatus(): Promise<TelemetryStatus> {
    return this.request<TelemetryStatus>('GET', '/admin/v1/telemetry/status')
  }

  async getTelemetryOverview(query?: {
    from?: string
    to?: string
    namespace?: string
    releaseGroup?: string
  }): Promise<TelemetryOverview> {
    const params = new URLSearchParams()
    if (query?.from) params.set('from', query.from)
    if (query?.to) params.set('to', query.to)
    if (query?.namespace) params.set('namespace', query.namespace)
    if (query?.releaseGroup) params.set('releaseGroup', query.releaseGroup)
    const qs = params.toString()
    return this.request<TelemetryOverview>('GET', `/admin/v1/telemetry/overview${qs ? `?${qs}` : ''}`)
  }

  async listTelemetryLogs(query?: {
    from?: string
    to?: string
    namespace?: string
    releaseGroup?: string
    operationId?: string
    routeKey?: string
    poolId?: string
    subject?: string
    statusClass?: string
    requestId?: string
    limit?: number
    cursor?: number
  }): Promise<TelemetryLogPage> {
    const params = new URLSearchParams()
    if (query?.from) params.set('from', query.from)
    if (query?.to) params.set('to', query.to)
    if (query?.namespace) params.set('namespace', query.namespace)
    if (query?.releaseGroup) params.set('releaseGroup', query.releaseGroup)
    if (query?.operationId) params.set('operationId', query.operationId)
    if (query?.routeKey) params.set('routeKey', query.routeKey)
    if (query?.poolId) params.set('poolId', query.poolId)
    if (query?.subject) params.set('subject', query.subject)
    if (query?.statusClass) params.set('statusClass', query.statusClass)
    if (query?.requestId) params.set('requestId', query.requestId)
    if (query?.limit != null) params.set('limit', String(query.limit))
    if (query?.cursor != null) params.set('cursor', String(query.cursor))
    const qs = params.toString()
    const page = await this.request<{ items?: unknown[]; nextCursor?: number }>(
      'GET',
      `/admin/v1/telemetry/logs${qs ? `?${qs}` : ''}`,
    )
    if (!Array.isArray(page.items)) throw new Error('Invalid telemetry logs response')
    return {
      items: page.items.map((row) => coerceTelemetryLog(row as Record<string, unknown>)),
      nextCursor: page.nextCursor,
    }
  }

  /** Read-only per-subject rollup; never reads the authoritative caller-keys configuration store. */
  async getTelemetryCallerKeyStats(query?: {
    namespace?: string
    releaseGroup?: string
    window?: string
  }): Promise<TelemetryCallerKeyStats> {
    const params = new URLSearchParams()
    if (query?.namespace) params.set('namespace', query.namespace)
    if (query?.releaseGroup) params.set('releaseGroup', query.releaseGroup)
    if (query?.window) params.set('window', query.window)
    const qs = params.toString()
    const res = await this.request<{ window?: string; items?: TelemetryCallerKeyStats['items'] }>(
      'GET',
      `/admin/v1/telemetry/caller-keys/stats${qs ? `?${qs}` : ''}`,
    )
    if (!Array.isArray(res.items) || (query?.window && res.window !== query.window)) {
      throw new Error('Invalid telemetry statistics response')
    }
    return { window: res.window ?? '24h', items: res.items }
  }

  async listReleaseHistory(query?: {
    releaseGroup?: string
    limit?: number
    cursor?: string
  }): Promise<ReleaseHistoryList> {
    const params = new URLSearchParams()
    if (query?.releaseGroup) params.set('releaseGroup', query.releaseGroup)
    if (query?.limit != null) params.set('limit', String(query.limit))
    if (query?.cursor) params.set('cursor', query.cursor)
    const qs = params.toString()
    return this.request<ReleaseHistoryList>('GET', `/admin/v1/releases${qs ? `?${qs}` : ''}`)
  }

  async listRevocations(releaseGroup?: string): Promise<RevocationList> {
    const params = new URLSearchParams()
    if (releaseGroup) params.set('releaseGroup', releaseGroup)
    const qs = params.toString()
    return this.request<RevocationList>('GET', `/admin/v1/revocations${qs ? `?${qs}` : ''}`)
  }

  async createRevocation(req: RevocationRequest): Promise<Revocation> {
    await this.requireAction('revocations.create', undefined, req.releaseGroup)
    // Forward only documented request fields. createdBy is derived by the Admin
    // server from the authorized token subject, never from the request body.
    const { requestId, releaseGroup, kind, versionId, cancelInFlight, reason } = req
    return this.request<Revocation>('POST', '/admin/v1/revocations', {
      body: {
        requestId, releaseGroup, kind, versionId, cancelInFlight,
        ...(reason ? { reason } : {}),
      },
      acceptStatuses: [202, 200],
    })
  }

  private async request<T>(
    method: string,
    path: string,
    opts: {
      body?: unknown
      ifMatch?: string
      expectEmpty?: boolean
      acceptStatuses?: number[]
      preserveConfig?: boolean
    } = {},
  ): Promise<T> {
    const headers: Record<string, string> = {
      Accept: 'application/json',
      'X-InferBraid-UI': '1',
    }
    const token = this.getToken?.()
    if (token) {
      headers.Authorization = `Bearer ${token}`
    }
    if (opts.ifMatch) {
      headers['If-Match'] = opts.ifMatch
    }
    let body: string | undefined
    if (opts.body !== undefined) {
      headers['Content-Type'] = 'application/json'
      body = JSON.stringify(opts.body)
    }

    if (this.active?.() === false || (this.access && !current(this.access))) throw new AdminAPIError({ code: 'expired', status: 409, message: expired })
    const res = await this.fetchImpl(`${this.baseUrl}${path}`, {
      cache: 'no-store',
      method,
      headers,
      body,
      ...(path.startsWith('/admin/v1/release') ? { signal: AbortSignal.timeout(15000), cache: 'no-store' as const } : {}),
      credentials: 'same-origin',
    })
    const accepted = opts.acceptStatuses ?? (opts.expectEmpty ? [204, 200] : [200])

    if (res.status === 401 || res.status === 403) {
      if (res.status === 401) this.invalidated?.()
      else if (path === '/admin/v1/capabilities') this.grantsChanged?.()
      const api = await readError(res, res.status === 401 ? ErrorCodes.Unauthorized : ErrorCodes.Forbidden)
      throw new AdminAPIError({ code: api.code, message: res.status === 401 ? 'Unauthorized' : denied, status: res.status })
    }

    if (!accepted.includes(res.status)) {
      const api = await readError(res, mapStatusCode(res.status))
      if (path.includes('/diagnostics/') || path.startsWith('/admin/v1/releases')) {
        throw new AdminAPIError({ code: api.code, status: res.status,
          message: res.status >= 500 ? 'Operation unavailable. Please retry.' : 'Operation rejected. Check permissions and the selected scope.' })
      }
      throw new AdminAPIError({ ...api, status: res.status })
    }

    if (opts.expectEmpty || res.status === 204) {
      return undefined as T
    }

    const text = await res.text()
    if (!text) {
      return undefined as T
    }
    return (opts.preserveConfig ? parseConfigJson(text) : JSON.parse(text)) as T
  }
}

function enc(value: string): string {
  return encodeURIComponent(value)
}

/**
 * Normalize telemetry log rows. The Admin contract uses camelCase JSON tags,
 * but legacy adapters and demo fixtures may still use Go field names, so both
 * spellings are read here.
 */
function coerceTelemetryLog(raw: Record<string, unknown>): import('./types').TelemetryRequestLog {
  const str = (camel: string, pascal: string) => {
    const value = raw[camel] ?? raw[pascal]
    return typeof value === 'string' ? value : ''
  }
  const num = (camel: string, pascal: string) => {
    const value = raw[camel] ?? raw[pascal]
    return typeof value === 'number' ? value : 0
  }
  const optNum = (camel: string, pascal: string) => {
    const value = raw[camel] ?? raw[pascal]
    if (value == null) return null
    return typeof value === 'number' ? value : null
  }
  return {
    id: num('id', 'ID'),
    tsUnixMs: num('tsUnixMs', 'TSUnixMs'),
    requestId: str('requestId', 'RequestID'),
    releaseGroup: str('releaseGroup', 'ReleaseGroup') || undefined,
    namespace: str('namespace', 'Namespace') || undefined,
    entryId: str('entryId', 'EntryID') || undefined,
    listener: str('listener', 'Listener') || undefined,
    routeKey: str('routeKey', 'RouteKey') || undefined,
    operationId: str('operationId', 'OperationID') || undefined,
    poolId: str('poolId', 'PoolID') || undefined,
    endpointId: str('endpointId', 'EndpointID') || undefined,
    subject: str('subject', 'Subject') || undefined,
    statusCode: num('statusCode', 'StatusCode') || undefined,
    result: str('result', 'Result') || undefined,
    failureKind: str('failureKind', 'FailureKind') || undefined,
    attempts: num('attempts', 'Attempts') || undefined,
    attemptFailures: str('attemptFailures', 'AttemptFailures') || undefined,
    attemptsSummary: coerceAttemptsSummary(raw.attemptsSummary ?? raw.AttemptsSummary),
    stream: Boolean(raw.stream ?? raw.Stream),
    durationMs: num('durationMs', 'DurationMs') || undefined,
    ttftMs: num('ttftMs', 'TTFTMs') || undefined,
    usageAvailability: str('usageAvailability', 'UsageAvailability') || undefined,
    usageSemantics: str('usageSemantics', 'UsageSemantics') || undefined,
    inputTokens: optNum('inputTokens', 'InputTokens'),
    outputTokens: optNum('outputTokens', 'OutputTokens'),
    totalTokens: optNum('totalTokens', 'TotalTokens'),
  }
}

function coerceAttemptsSummary(raw: unknown): import('./types').TelemetryAttemptsSummary | undefined {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined
  const value = raw as Record<string, unknown>
  const summary: import('./types').TelemetryAttemptsSummary = {}
  const count = value.failureCount ?? value.FailureCount ?? value.failedAttempts
  if (typeof count === 'number') summary.failureCount = count
  if (typeof value.attempts === 'number') summary.attempts = value.attempts
  const kinds = value.failureKinds ?? value.FailureKinds
  if (Array.isArray(kinds)) {
    summary.failureKinds = kinds.filter((item): item is string => typeof item === 'string')
  }
  if (Array.isArray(value.failures)) {
    summary.failures = value.failures
      .filter((item): item is Record<string, unknown> => Boolean(item) && typeof item === 'object')
      .map((item) => ({
        poolId: typeof item.poolId === 'string' ? item.poolId : undefined,
        failureKind: typeof item.failureKind === 'string' ? item.failureKind : undefined,
      }))
  }
  return Object.keys(summary).length > 0 ? summary : undefined
}

function encodeMaterial(text: string): string {
  // OpenAPI format: byte. Encode UTF-8 bytes before sending the write-only field.
  let bytes = ''
  for (const byte of new TextEncoder().encode(text)) bytes += String.fromCharCode(byte)
  return btoa(bytes)
}

function mapStatusCode(status: number): string {
  switch (status) {
    case 400:
      return ErrorCodes.InvalidArgument
    case 404:
      return ErrorCodes.NotFound
    case 409:
      return ErrorCodes.Conflict
    case 412:
      return ErrorCodes.PreconditionMismatch
    case 422:
      return ErrorCodes.DependencyUnsatisfied
    case 503:
      return ErrorCodes.Unavailable
    default:
      return ErrorCodes.Unavailable
  }
}

async function readError(res: Response, fallbackCode: string): Promise<APIError> {
  try {
    const json: unknown = await res.json()
    if (isAPIErrorBody(json)) {
      return json
    }
    if (json && typeof json === 'object' && 'error' in json) {
      const err = (json as { error?: string }).error
      return {
        code: fallbackCode,
        message: err ?? (res.statusText || 'request failed'),
        status: res.status,
      }
    }
  } catch {
    // fall through
  }
  return {
    code: fallbackCode,
    message: res.statusText || 'request failed',
    status: res.status,
  }
}
