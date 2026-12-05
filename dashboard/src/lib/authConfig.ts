import type { PluginMount } from '../api/types'

/** One caller key. A blank secret keeps the stored binding identified by `id`. */
export interface ApiKeyRow {
  secret: string
  subject: string
  id?: string
  attrs?: Record<string, string>
  allowedModels?: string[]
  originalSubject?: string
  binding?: unknown
}

export interface JwtDraft {
  issuer: string
  algorithm: 'HS256' | 'RS256'
  hmacSecret: string
  rsaPublicKeyPEM: string
}

export interface ForwardAuthDraft {
  url: string
  subjectHeader: string
}

export interface AuthDraft {
  plugin: string
  apiKeys: ApiKeyRow[]
  useGlobalKeys?: boolean
  jwt: JwtDraft
  forward: ForwardAuthDraft
}

export function isGlobalApiKeysConfig(config: unknown): boolean {
  return record(config)?.useGlobalKeys === true
}

export function emptyJwtDraft(): JwtDraft {
  return { issuer: '', algorithm: 'HS256', hmacSecret: '', rsaPublicKeyPEM: '' }
}

export function emptyForwardDraft(): ForwardAuthDraft {
  return { url: '', subjectHeader: 'X-Auth-User' }
}

export function apiKeyRowsFromConfig(config: unknown): ApiKeyRow[] {
  const raw = record(config)
  const metadata = raw?.callerKeys
  if (Array.isArray(metadata)) {
    return metadata.flatMap((item) => {
      const row = record(item)
      const subject = subjectOf(row)
      if (!subject) return []
      const id = typeof row?.id === 'string' ? row.id : ''
      return [{
        secret: '',
        subject,
        ...(id ? { id } : {}),
        ...(row?.attrs && typeof row.attrs === 'object' ? { attrs: row.attrs as Record<string, string> } : {}),
        ...(Array.isArray(row?.allowedModels) ? { allowedModels: row.allowedModels as string[] } : {}),
      }]
    })
  }
  // Legacy plaintext keys must never be echoed back. Only the binding
  // metadata is shown; an edit can keep it by id or replace it with a secret.
  const keys = record(raw?.keys)
  if (!keys) return []
  return Object.values(keys).flatMap((binding) => {
    const subject = subjectOf(binding)
    if (!subject) return []
    return [{ secret: '', subject, originalSubject: subject, binding }]
  })
}

export function jwtDraftFromConfig(config: unknown): JwtDraft {
  const raw = record(config)
  const algorithm = raw?.algorithm === 'RS256' ? 'RS256' : 'HS256'
  return {
    issuer: typeof raw?.issuer === 'string' ? raw.issuer : '',
    algorithm,
    hmacSecret: '',
    rsaPublicKeyPEM: typeof raw?.rsaPublicKeyPEM === 'string' ? raw.rsaPublicKeyPEM : '',
  }
}

export function forwardDraftFromConfig(config: unknown): ForwardAuthDraft {
  const raw = record(config)
  const mapping = record(raw?.mapping)
  const header = typeof mapping?.subjectHeader === 'string' ? mapping.subjectHeader : ''
  return {
    url: typeof raw?.url === 'string' ? raw.url : '',
    subjectHeader: header || 'X-Auth-User',
  }
}

export function buildPrimaryAuth(draft: AuthDraft, previous?: PluginMount): { mount?: PluginMount; error?: string } {
  const plugin = draft.plugin.trim()
  if (!plugin) return { error: 'Authentication plugin is required.' }
  const base = record(previous?.active === plugin ? previous.config : undefined) ?? {}

  if (plugin === 'api-key@builtin') {
    const useGlobal = Boolean(draft.useGlobalKeys)
    const nonEmpty = draft.apiKeys.filter((row) => row.secret.trim() || row.id?.trim() || row.subject.trim())
    if (!useGlobal || nonEmpty.length > 0) {
      const error = apiKeyError(useGlobal ? nonEmpty : draft.apiKeys)
      if (error) return { error }
    }
    const callerKeys = nonEmpty.map((row) => ({
      ...(row.id ? { id: row.id } : {}),
      subject: row.subject.trim(),
      ...(row.attrs ? { attrs: row.attrs } : {}),
      ...(row.allowedModels !== undefined ? { allowedModels: row.allowedModels } : {}),
      ...(row.secret.trim() ? { secret: row.secret.trim() } : {}),
    }))
    const config: Record<string, unknown> = {
      ...base,
      callerKeys,
      ...(useGlobal ? { useGlobalKeys: true } : {}),
    }
    if (!useGlobal) delete config.useGlobalKeys
    // Read-only values are never resent; the server keeps stored credential
    // material for entries that carry an id and no new secret.
    delete config.keys
    delete config.keyHashes
    delete config.hmacSecret
    return { mount: { active: plugin, config } }
  }

  if (plugin === 'jwt@builtin') {
    const issuer = draft.jwt.issuer.trim()
    if (!issuer) return { error: 'Token issuer is required for jwt@builtin.' }
    const config: Record<string, unknown> = { ...base, issuer, algorithm: draft.jwt.algorithm }
    if (draft.jwt.algorithm === 'RS256') {
      const pem = draft.jwt.rsaPublicKeyPEM.trim()
      if (!pem) return { error: 'RSA public key PEM is required for RS256.' }
      config.rsaPublicKeyPEM = pem
      delete config.hmacSecret
    } else {
      // A blank field means keep the stored key; the Admin layer resolves it.
      config.hmacSecret = draft.jwt.hmacSecret.trim()
      config.algorithm = 'HS256'
      delete config.rsaPublicKeyPEM
    }
    return { mount: { active: plugin, config } }
  }

  if (plugin === 'forward-auth@builtin') {
    const url = draft.forward.url.trim()
    const subjectHeader = draft.forward.subjectHeader.trim()
    if (!/^https?:\/\//i.test(url)) return { error: 'Auth service URL must be an absolute http or https URL.' }
    if (!subjectHeader) return { error: 'Subject response header is required.' }
    const mapping = record(base.mapping) ?? {}
    return {
      mount: {
        active: plugin,
        config: { ...base, url, mapping: { ...mapping, subjectHeader } },
      },
    }
  }

  return { mount: { ...(previous?.active === plugin ? previous : {}), active: plugin } }
}

export function primaryAuthFromForm(fields: FormData): {
  mount?: PluginMount
  authMode?: 'public' | 'trusted'
  error?: string
} {
  const auth = String(fields.get('callerAuth') ?? '').trim()
  if (auth === 'anonymous' || auth === '') return { authMode: 'trusted' }
  if (auth === 'global-api-key') {
    return {
      authMode: 'public',
      mount: { active: 'api-key@builtin', config: { header: 'Authorization', useGlobalKeys: true } },
    }
  }
  const authMode = auth === 'plugin' ? 'public' : 'trusted'
  if (auth !== 'plugin') return { error: 'Choose how callers authenticate before saving the entry.' }
  const plugin = String(fields.get('authPlugin') ?? '')
  const useGlobalKeys = fields.get('useGlobalKeys') === 'on'
  const apiKey = String(fields.get('apiKey') ?? '')
  const apiKeySubject = String(fields.get('apiKeySubject') ?? '')
  if (plugin === 'api-key@builtin' && useGlobalKeys && !apiKey.trim() && !apiKeySubject.trim()) {
    return {
      authMode: 'public',
      mount: { active: 'api-key@builtin', config: { header: 'Authorization', useGlobalKeys: true } },
    }
  }
  const algorithm = String(fields.get('jwtAlgorithm') ?? 'HS256')
  const savedId = String(fields.get('apiKeyId') ?? '').trim()
  const result = buildPrimaryAuth({
    plugin,
    useGlobalKeys,
    apiKeys: [{
      secret: apiKey,
      subject: apiKeySubject,
      ...(savedId ? { id: savedId } : {}),
    }],
    jwt: {
      issuer: String(fields.get('jwtIssuer') ?? ''),
      algorithm: algorithm === 'RS256' ? 'RS256' : 'HS256',
      hmacSecret: String(fields.get('jwtHmacSecret') ?? ''),
      rsaPublicKeyPEM: String(fields.get('jwtRsaPublicKey') ?? ''),
    },
    forward: {
      url: String(fields.get('forwardAuthUrl') ?? ''),
      subjectHeader: String(fields.get('forwardSubjectHeader') ?? ''),
    },
  })
  // The create dialog has no stored key to keep, so the write-only field is
  // enough. The Admin layer converts it to hashed material before storage.
  if (result.mount?.active === 'api-key@builtin') {
    const config = record(result.mount.config) ?? {}
    const rows = Array.isArray(config.callerKeys) ? config.callerKeys : []
    const keys: Record<string, unknown> = {}
    for (const item of rows) {
      const row = record(item)
      const secret = typeof row?.secret === 'string' ? row.secret : ''
      if (!secret) continue
      keys[secret] = typeof row?.subject === 'string' ? row.subject : ''
    }
    delete config.callerKeys
    if (Object.keys(keys).length > 0 || !useGlobalKeys) {
      config.keys = keys
    }
    result.mount = { ...result.mount, config }
  }
  return { ...result, authMode }
}

function apiKeyError(rows: ApiKeyRow[]): string | null {
  const resolved = rows.map((row) => ({
    secret: row.secret.trim(),
    id: row.id?.trim() ?? '',
    subject: row.subject.trim(),
  })).filter((row) => row.secret || row.id || row.subject)
  if (resolved.length === 0) return 'Add the caller key and the identity it should map to.'
  for (const row of resolved) {
    if (!row.subject) return 'Each caller key needs an identity.'
    if (!row.secret && !row.id) return 'Each caller key needs a new secret or a saved key to keep.'
  }
  const seen = new Set<string>()
  for (const row of resolved) {
    if (!row.secret) continue
    if (seen.has(row.secret)) return 'Caller keys must be unique.'
    seen.add(row.secret)
  }
  return null
}

function subjectOf(binding: unknown): string {
  if (typeof binding === 'string') return binding.trim()
  const subject = record(binding)?.subject
  return typeof subject === 'string' ? subject.trim() : ''
}

function record(value: unknown): Record<string, unknown> | undefined {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return undefined
  return value as Record<string, unknown>
}
