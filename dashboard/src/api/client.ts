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

  async getStatus(): Promise<Status> {
    return this.request<Status>('GET', '/admin/v1/status')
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
    throw new AdminAPIError(await readError(res, mapStatusCode(res.status)))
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
    const res = await this.request<{ plugins?: BuiltinPluginInfo[] }>('GET', '/admin/v1/plugins')
    return res.plugins ?? []
  }

  async getEntry(ns: string, id: string): Promise<Entry> {
    return this.request<Entry>('GET', `/admin/v1/namespaces/${enc(ns)}/entries/${enc(id)}`)
  }

  async putEntry(ns: string, id: string, spec: EntrySpec & { authMode?: 'public' | 'trusted' }, ifMatch?: string): Promise<Entry> {
    return this.request<Entry>('PUT', `/admin/v1/namespaces/${enc(ns)}/entries/${enc(id)}`, {
      body: spec,
      ifMatch,
    })
  }

  async deleteEntry(ns: string, id: string, ifMatch?: string): Promise<void> {
    await this.request<void>('DELETE', `/admin/v1/namespaces/${enc(ns)}/entries/${enc(id)}`, {
      ifMatch,
      expectEmpty: true,
    })
  }

  async getRoute(ns: string, entryId: string, name: string): Promise<ModelRoute> {
    return this.request<ModelRoute>('GET', `/admin/v1/namespaces/${enc(ns)}/entries/${enc(entryId)}/routes/${enc(name)}`)
  }

  async putRoute(ns: string, entryId: string, name: string, spec: ModelRouteSpec, ifMatch?: string): Promise<ModelRoute> {
    return this.request<ModelRoute>('PUT', `/admin/v1/namespaces/${enc(ns)}/entries/${enc(entryId)}/routes/${enc(name)}`, {
      body: spec,
      ifMatch,
    })
  }

  async deleteRoute(ns: string, entryId: string, name: string, ifMatch?: string): Promise<void> {
    await this.request<void>('DELETE', `/admin/v1/namespaces/${enc(ns)}/entries/${enc(entryId)}/routes/${enc(name)}`, {
      ifMatch,
      expectEmpty: true,
    })
  }

  async getPool(ns: string, name: string): Promise<BackendPool> {
    return this.request<BackendPool>('GET', `/admin/v1/namespaces/${enc(ns)}/pools/${enc(name)}`)
  }

  async putPool(ns: string, name: string, spec: BackendPoolSpec, ifMatch?: string): Promise<BackendPool> {
    return this.request<BackendPool>('PUT', `/admin/v1/namespaces/${enc(ns)}/pools/${enc(name)}`, {
      body: spec,
      ifMatch,
    })
  }

  async deletePool(ns: string, name: string, ifMatch?: string): Promise<void> {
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
    return this.request<Credential>('PUT', `/admin/v1/namespaces/${enc(ns)}/credentials/${enc(name)}`, {
      body: { ...write, material: encodeMaterial(write.material) },
      ifMatch,
    })
  }

  async deleteCredential(ns: string, name: string, ifMatch?: string): Promise<void> {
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
    return this.request<CallerKeyWriteResponse>('PUT', `/admin/v1/namespaces/${enc(ns)}/caller-keys/${enc(name)}`, {
      body: write,
      ifMatch,
    })
  }

  async deleteCallerKey(ns: string, name: string, ifMatch?: string): Promise<void> {
    await this.request<void>('DELETE', `/admin/v1/namespaces/${enc(ns)}/caller-keys/${enc(name)}`, {
      ifMatch,
      expectEmpty: true,
    })
  }

  async previewRelease(req: PreviewRequest): Promise<PreviewResponse> {
    return this.request<PreviewResponse>('POST', '/admin/v1/releases/preview', { body: req })
  }

  async createRelease(req: ReleaseRequest): Promise<Release> {
    return this.request<Release>('POST', '/admin/v1/releases', { body: req, acceptStatuses: [202, 200] })
  }

  async getRelease(id: string): Promise<Release> {
    return this.request<Release>('GET', `/admin/v1/releases/${enc(id)}`)
  }

  /**
   * Explain is stubbed until I-03 wires full diagnostics. The client still calls the Admin path;
   * fixture/backends may return a stub payload.
   */
  async explain(req: ExplainRequest): Promise<ExplainResponse> {
    return this.request<ExplainResponse>('POST', '/admin/v1/diagnostics/explain', { body: req })
  }

  private async request<T>(
    method: string,
    path: string,
    opts: {
      body?: unknown
      ifMatch?: string
      expectEmpty?: boolean
      acceptStatuses?: number[]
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

    const res = await this.fetchImpl(`${this.baseUrl}${path}`, {
      method,
      headers,
      body,
      credentials: 'same-origin',
    })
    const accepted = opts.acceptStatuses ?? (opts.expectEmpty ? [204, 200] : [200])

    if (res.status === 401 || res.status === 403) {
      const api = await readError(res, res.status === 401 ? ErrorCodes.Unauthorized : ErrorCodes.Forbidden)
      throw new AdminAPIError(api)
    }

    if (!accepted.includes(res.status)) {
      throw new AdminAPIError(await readError(res, mapStatusCode(res.status)))
    }

    if (opts.expectEmpty || res.status === 204) {
      return undefined as T
    }

    const text = await res.text()
    if (!text) {
      return undefined as T
    }
    return JSON.parse(text) as T
  }
}

function enc(value: string): string {
  return encodeURIComponent(value)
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
