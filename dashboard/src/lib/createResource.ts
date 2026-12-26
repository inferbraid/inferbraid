import { parseConfigJson } from './configJson'
import type { BackendPoolSpec, CredentialWrite, Endpoint, EntryWrite, ModelRouteSpec, StagePipeline } from '../api/types'
import { primaryAuthFromForm } from './authConfig'
import { buildL1Pipeline, buildObserverMounts, l2PresetById, maxEditableL1FailoverAttempts } from './catalog'
import { validateBackendPoolSpec, validateEntrySpec } from './validation'

type ResourceConfig =
  | { kind: 'entry'; spec: EntryWrite }
  | { kind: 'pool'; spec: BackendPoolSpec }
  | { kind: 'route'; entryId: string; spec: ModelRouteSpec }
  | { kind: 'credential'; write: CredentialWrite }

export type NewResource = ResourceConfig & { namespace: string; name: string }
export type NewResourceKind = NewResource['kind']

export function readResourceDraft(kind: NewResourceKind, fields: FormData): NewResource {
  const field = (name: string) => String(fields.get(name) ?? '').trim()
  const namespace = field('namespace')
  const name = field('name')
  if (!isSegment(namespace) || !isSegment(name)) {
    throw new Error('Namespace and name must not contain spaces or slashes, or be "." or "..".')
  }
  const identity = { namespace, name }

  switch (kind) {
    case 'entry': {
      const auth = primaryAuthFromForm(fields)
      if (auth.error) throw new Error(auth.error)
      const observers = fields.getAll('observer').map((value) => String(value).trim()).filter(Boolean)
      const spec: EntryWrite = {
        releaseGroup: field('releaseGroup') || 'default',
        // Current Core data-plane HTTP front is the logical listener "data".
        listener: field('listener') || 'data',
        host: field('host'),
        pathPrefix: field('pathPrefix') || '/',
        matchMode: field('matchMode') || 'by_model',
        protocol: { active: field('protocol') || 'openai-chat@builtin' },
        authMode: auth.authMode,
        ...(auth.mount ? { primaryAuth: auth.mount } : {}),
        ...(observers.length ? { observerPlugins: buildObserverMounts(observers) } : {}),
      }
      const invalid = validateEntrySpec(spec)[0]
      if (invalid) throw new Error(invalid.message)
      return { kind, ...identity, spec }
    }
    case 'pool': {
      const address = field('endpoint')
      const credentialRef = field('credentialRef')
      if (credentialRef && !isSegment(credentialRef)) {
        throw new Error('Enter a credential name in the same namespace.')
      }
      const kindValue = field('poolKind') || 'self_hosted'
      const l2Pipeline = kindValue === 'self_hosted'
        ? readL2Pipeline(fields.get('l2Pipeline'), field('l2Preset') || 'baseline')
        : {}
      const spec: BackendPoolSpec = {
        kind: kindValue,
        protocol: { active: field('protocol') || 'openai-chat@builtin' },
        upstreamModel: field('upstreamModel') || undefined,
        upstreamAuth: credentialRef ? 'credential' : 'none',
        credentialRef: credentialRef || undefined,
        capabilities: {
          operation: field('operation') || 'openai.chat',
          ...(fields.has('streaming') ? { streaming: 'true' } : {}),
        },
        staticEndpoints: [{ id: newEndpointID(), generation: '1', address, selectable: true }],
        l2Pipeline,
      }
      const invalid = validateBackendPoolSpec(spec)[0]
      if (invalid) throw new Error(`${invalid.field}: ${invalid.message}`)
      return { kind, ...identity, spec }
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
      const targets = [{ pool, weight: 100 }]
      const maxAttempts = Number(field('failoverMaxAttempts') || '2')
      if (!Number.isSafeInteger(maxAttempts) || maxAttempts < 1 || maxAttempts > maxEditableL1FailoverAttempts) {
        throw new Error(`Failover attempts must be an integer from 1 to ${maxEditableL1FailoverAttempts}.`)
      }
      return {
        kind, ...identity, entryId,
        spec: {
          model: model || undefined,
          routeKey: routeKey || undefined,
          operationId: field('operation') || 'openai.chat',
          targets,
          l1Pipeline: buildL1Pipeline(field('l1Preset') || 'weights', targets, {
            maxAttempts,
          }),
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

/** Endpoint IDs are stable identities, never derived from list position. */
export function newEndpointID(existing: Endpoint[] = []): string {
  const used = new Set(existing.map((item) => item.id))
  for (let attempt = 0; attempt < 8; attempt++) {
    const bytes = crypto.getRandomValues(new Uint8Array(6))
    const id = `ep-${Array.from(bytes, (byte) => byte.toString(16).padStart(2, '0')).join('')}`
    if (!used.has(id)) return id
  }
  return `ep-${Date.now().toString(16)}-${used.size}`
}

function clonePipeline(pipeline?: StagePipeline): StagePipeline {
  return pipeline ? JSON.parse(JSON.stringify(pipeline)) as StagePipeline : {}
}

function readL2Pipeline(raw: FormDataEntryValue | null, presetId: string): StagePipeline {
  if (typeof raw === 'string' && raw.trim()) {
    const parsed = parseConfigJson(raw)
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) throw new Error('Invalid L2 pipeline')
    return parsed as StagePipeline
  }
  return clonePipeline(l2PresetById(presetId)?.pipeline)
}

export function isSegment(value: string): boolean {
  return value !== '.' && value !== '..' && /^[^\s/\\]+$/u.test(value)
}
