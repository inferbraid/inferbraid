import { useFormCopy } from '../formCopy'
import type { ListedResource, ProbeUpstreamResponse } from '../../api/types'

export interface PoolProbeState {
  loading?: boolean
  result?: ProbeUpstreamResponse
  error?: string
}

export interface PoolRowActionsProps {
  resource: ListedResource
  external: boolean
  syncAllowed?: boolean
  probe?: PoolProbeState
  onProbe: () => void
  onSync: () => void
  onEdit: () => void
}

const CONTROL_PLANE_UNREACHABLE = 'control_plane_network_unreachable'

/** Inline row actions: no nested dialogs over the pool editor. */
export function PoolRowActions({ resource, external, syncAllowed = true, probe, onProbe, onSync, onEdit }: PoolRowActionsProps) {
  const { copy } = useFormCopy()
  const name = resource.meta.name
  const ok = Boolean(probe?.result?.ok)
  const models = probe?.result?.models ?? []
  const canSync = syncAllowed && external && ok && models.length > 0
  const result = probe?.result
  return (
    <div className="stack gap-1 text-xs" data-testid={`pool-row-actions-${name}`}>
      <div className="flex flex-wrap gap-1">
        <button type="button" className="btn py-1 text-xs" disabled={probe?.loading} data-testid={`probe-pool-${name}`} onClick={onProbe}>
          {probe?.loading ? copy("Probing…") : copy("Probe")}
        </button>
        <button
          type="button"
          className="btn py-1 text-xs"
          disabled={!canSync}
          title={external ? copy("Requires a successful control-plane probe with models") : copy("Self-hosted pools do not support Sync Models")}
          data-testid={`sync-pool-${name}`}
          onClick={onSync}
        >
          {copy("Sync")}
        </button>
        <button type="button" className="btn py-1 text-xs" data-testid={`edit-pool-row-${name}`} onClick={onEdit}>{copy("Edit")}</button>
      </div>
      {result ? (
        <p className={result.ok ? 'ok px-2 py-1 wrap-anywhere' : 'error px-2 py-1 wrap-anywhere'} role="status" data-testid={`pool-probe-inline-${name}`}>
          <span className="font-mono">probeOrigin: {result.probeOrigin || 'control-plane'}</span>
          {' · '}{result.ok ? 'OK' : copy("Failed")} · {result.statusCode ?? '—'} · {result.latencyMs ?? '—'} ms · {result.modelCount ?? result.models?.length ?? '—'} {copy('models')}
          {!result.ok && result.errorCode === CONTROL_PLANE_UNREACHABLE ? copy(" · Control-plane network unreachable") : ''}
        </p>
      ) : null}
      {probe?.error ? <p className="error px-2 py-1" role="alert">{probe.error}</p> : null}
      {!external ? <p className="muted">{copy("Self-hosted: no Sync Models.")}</p> : null}
    </div>
  )
}
