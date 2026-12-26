import { createContext, useCallback, useLayoutEffect, useRef, useState } from 'react'
import { AdminAPIError, type AdminClient } from '../../api/client'
import type { PreviewRequest, PreviewResponse, Release, ReleaseRequest, ResourceSelection } from '../../api/types'
import { blockingIssues } from '../../lib/validation'

export const denied = 'Request permission to access this release group.'
export const unsupported = 'Safe publishing unavailable. Check the Admin version and release configuration.'
export const managed = 'GitOps managed. Use the approved change process.'
const pendingMessage = 'Result pending confirmation. Check the original request before publishing again.'

export function releaseError(error: unknown) {
  if (error instanceof AdminAPIError) {
    if ([401, 403].includes(error.status)) return denied
    if ([400, 404, 405, 501].includes(error.status)) return unsupported
    if (error.status === 422) return '422 dependency_unsatisfied. Check dependencies and revocations. No bypass rollback was attempted.'
    if (error.status === 409) return 'Release conflict. Refresh the group and preview again.'
  }
  return 'Release unavailable. Check access and try again.'
}

type Identity = Pick<Release, 'releaseGroup' | 'requestId' | 'baseRevision'> & { id?: string; candidateRevision?: string }
type Lock = { input: ReleaseRequest; candidateRevision?: string; expires?: number }
type State = {
  busy?: boolean
  lock?: Lock
  pending?: Identity
  result?: Release
  message?: string
  error?: string
}

function selectionsOf(items: ResourceSelection[]) {
  return items.map(({ namespace, kind, name, revision }) => ({ namespace, kind, name, revision }))
}

// Admin accepts short wire kinds but the compiler projects canonical type names.
// Normalize only for comparison. Confirmation reuses the original spelling and order.
const aliases = new Map([
  ['Entry', 'entry'], ['ModelRoute', 'route'], ['BackendPool', 'pool'],
  ['Credential', 'credential'], ['PluginVersion', 'plugin'],
])

export function selectionKey({ namespace, kind, name }: ResourceSelection) {
  return JSON.stringify([namespace, aliases.get(kind) ?? kind, name])
}

function sameSelection(a: ResourceSelection[], b: ResourceSelection[]) {
  const keys = (items: ResourceSelection[]) => items.map(item => JSON.stringify([selectionKey(item), item.revision])).sort()
  return JSON.stringify(keys(a)) === JSON.stringify(keys(b))
}

function matches(identity: Identity, release: Release) {
  return typeof release?.id === 'string' && release.id && typeof release.candidateRevision === 'string' && (!identity.id || release.id === identity.id) &&
    release.releaseGroup === identity.releaseGroup && release.requestId === identity.requestId &&
    release.baseRevision === identity.baseRevision &&
    (!identity.candidateRevision || release.candidateRevision === identity.candidateRevision)
}

// The two tabs share the unresolved request, but never a preview.
export const ReleaseIntentContext = createContext<ReturnType<typeof useReleaseIntent> | null>(null)

export function useReleaseIntent(client?: AdminClient) {
  const [state, set] = useState<State>({})
  const generation = useRef(0)
  const running = useRef(false)

  const cancel = useCallback(() => {
    generation.current++
    running.current = false
  }, [])
  useLayoutEffect(() => cancel, [client, cancel])

  const invalidate = useCallback(() => {
    cancel()
    set(old => old.pending ? { pending: old.pending, message: pendingMessage } : {})
  }, [cancel])

  useLayoutEffect(() => {
    if (!state.lock?.expires) return
    const timer = window.setTimeout(() => set({ error: 'Preview expired. Preview again.' }),
      Math.min(2147483647, Math.max(0, state.lock.expires - Date.now())))
    return () => window.clearTimeout(timer)
  }, [state.lock])

  async function run(work: () => Promise<State>, pending?: Identity) {
    if (running.current) return
    running.current = true
    const attempt = ++generation.current
    set({ busy: true, pending })
    try {
      const next = await work()
      if (attempt === generation.current) set(next)
    } catch (error) {
      if (attempt !== generation.current) return
      const status = error instanceof AdminAPIError ? error.status : 0
      const uncertain = pending && (!status || status === 408 || status >= 500 || status === 404)
      set(uncertain ? { pending, message: pendingMessage } : { error: releaseError(error) })
    } finally {
      if (attempt === generation.current) running.current = false
    }
  }

  function preview(releaseGroup: string, baseRevision: string, items: ResourceSelection[],
    send: (req: PreviewRequest) => Promise<PreviewResponse>, restricted = false) {
    if (state.pending || !releaseGroup) return
    return run(async () => {
      const selections = selectionsOf(items)
      if (!selections.length || selections.some(item => !item.revision)) return { error: 'Refresh declaration versions first.' }
      const bytes = crypto.getRandomValues(new Uint8Array(16))
      const requestId = 'dashboard-' + Array.from(bytes, b => b.toString(16).padStart(2, '0')).join('')
      const input = { releaseGroup, baseRevision, selections, requestId }
      const response = await send(structuredClone(input))
      if (blockingIssues(response?.issues).length) return { error: 'Preview blocked. Check dependencies and revocations.' }
      const { previewRef, diff } = response ?? {}
      if (typeof previewRef !== 'string' || !previewRef.trim() || !client?.getReleaseRequest) return { error: unsupported }
      if ((diff?.baseRevision !== undefined && diff.baseRevision !== baseRevision) ||
          (diff?.selected && !sameSelection(diff.selected, selections))) return { error: 'Selection changed. Preview again.' }
      if (restricted) return { message: 'Preview only. Publishing explicit L1 Select mounts is unavailable.' }
      const expires = response.expiresAt ? Date.parse(response.expiresAt) : undefined
      if (expires !== undefined && !(expires > Date.now())) return { error: 'Preview expired. Preview again.' }
      return {
        lock: { input: { ...input, previewRef }, candidateRevision: diff?.candidateRevision, expires },
        message: 'Preview locked. Confirm the selected declaration versions.',
      }
    })
  }

  function accept(identity: Identity, release: Release): State {
    if (!matches(identity, release)) return { pending: identity, message: pendingMessage }
    if (blockingIssues(release.issues).length) return { pending: { ...identity, id: release.id }, error: 'Release reported blocking issues. Check the release.' }
    return { result: release, message: release.state === 'Converged' ? 'Release converged.' : 'Release recorded. Convergence not confirmed.' }
  }

  function publish(send: (req: ReleaseRequest) => Promise<Release>) {
    const lock = state.lock
    if (!lock || state.pending) return
    if (lock.expires && lock.expires <= Date.now()) return set({ error: 'Preview expired. Preview again.' })
    const { releaseGroup, baseRevision, requestId } = lock.input
    const identity = { releaseGroup, baseRevision, requestId, candidateRevision: lock.candidateRevision }
    return run(async () => accept(identity, await send(structuredClone(lock.input))), identity)
  }

  function lookup(known = state.result) {
    const identity = state.pending ?? (known && {
      id: known.id, requestId: known.requestId, releaseGroup: known.releaseGroup,
      candidateRevision: known.candidateRevision, baseRevision: known.baseRevision,
    })
    if (!client || !identity) return
    return run(async () => {
      const release = identity.id ? await client.getRelease(identity.id)
        : await client.getReleaseRequest(identity.releaseGroup, identity.requestId)
      return accept(identity, release)
    }, identity)
  }

  return { ...state, preview, publish, lookup, invalidate }
}
