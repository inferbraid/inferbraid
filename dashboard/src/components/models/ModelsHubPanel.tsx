import { useI18n } from '../../i18n'
import { modelsCopy } from '../../i18n/models'
import type { AdminClient } from '../../api/client'
import { getReleaseGroups } from '../../lib/release'
import { useMemo, useState } from 'react'
import type { Entry, ModelRoute, ResourceSelection, Status } from '../../api/types'
import { defaultDataBaseUrl, protocolFromOperation } from '../../lib/dataPlane'
import { selectedModelRow } from '../../lib/entryAddress'
import { selectionLookup } from './releaseEvidence'
import { QuickConnectDrawer } from './QuickConnectDrawer'

export interface ModelRow {
  namespace: string
  model: string
  routeKey: string
  routeName: string
  entryId: string
  entryHost?: string
  listener?: string
  prefix?: string
  entryRevision?: string
  committedRevision?: string
  authentication?: string
  releaseGroup?: string
  pools: Array<{ pool: string; weight: number }>
  operationId: string
  l1Summary: string[]
  revision: string
  published?: boolean
}

export interface ModelGroup {
  key: string
  namespace: string
  entryId: string
  entryHost?: string
  rows: ModelRow[]
}

export interface ModelsHubPageProps {
  client?: AdminClient
  entries: Entry[]
  routes: ModelRoute[]
  onOpenPlayground?: (row: ModelRow) => void
  /** Group convergence alone cannot verify draft revisions. */
  status?: Status | null
  /** Optional converged plan projection (e.g. preview diff selected declarations). */
  liveSelections?: ResourceSelection[] | null
  /** Override of the current data-plane base URL for generated snippets. */
  dataBaseUrl?: string
  /** Open the Quick Connect drawer for this model on mount. */
  initialModel?: string
  initialRow?: ModelRow
}

const L1_STAGES = ['match', 'filter', 'select', 'admit', 'failover', 'score', 'pick', 'postSchedule'] as const

export function ModelsHubPage(props: ModelsHubPageProps) {
  const { entries, routes, status, liveSelections } = props
  const groups = useMemo(() => aggregateModelGroups(entries, routes, status, liveSelections), [entries, routes, status, liveSelections])
  // Reset both the drawer and its verification cache when the observed snapshot changes.
  const snapshot = JSON.stringify([getReleaseGroups(status), groups.map(group => [
    group.key, group.rows.map(row => [row.releaseGroup, row.entryRevision, row.routeName, row.revision, row.published]),
  ])])
  return <ModelInventory key={snapshot} {...props} groups={groups} />
}

function ModelInventory({
  client, groups, onOpenPlayground, liveSelections, dataBaseUrl, initialModel, initialRow,
}: ModelsHubPageProps & { groups: ModelGroup[] }) {
  const copy = modelsCopy[useI18n().locale]
  const [verified, setVerified] = useState(() => new Map<string, ReturnType<typeof selectionLookup>>())
  const scope = (row: ModelRow) => JSON.stringify([row.namespace, row.releaseGroup, row.committedRevision])
  const rows = groups.flatMap(group => group.rows)
  const matches = rows.filter(row => row.model === initialModel)
  const restored = initialRow ? selectedModelRow(rows, initialRow) : matches.length === 1 ? matches[0] : undefined
  const [connectModel, setConnectModel] = useState<ModelRow | null>(restored ?? null)
  function applied(row: ModelRow) {
    const selections = verified.get(scope(row))
    return selections ? selections(row) : row.published
  }
  function record(row: ModelRow, selections?: ResourceSelection[]) {
    setVerified(previous => {
      const next = new Map(previous)
      // A failed or outdated group check also invalidates earlier evidence for its other namespaces.
      if (!selections) {
        for (const candidate of rows) {
          if (candidate.releaseGroup === row.releaseGroup) next.set(scope(candidate), selectionLookup())
        }
      } else {
        next.set(scope(row), selectionLookup(selections))
      }
      return next
    })
  }
  const states = rows.map(applied)
  const publishedCount = states.filter(state => state === true).length
  const draftCount = states.filter(state => state === false).length

  return (
    <div className="stack gap-4" data-testid="models-hub">
      <div className="flex flex-wrap items-center gap-3 text-xs text-slate-600">
        <span className="badge badge-ready">{copy.applied} {publishedCount}</span>
        <span className="badge badge-pending">{copy.draft} {draftCount}</span>
        <span className="badge badge-neutral">{copy.unverified} {rows.length - publishedCount - draftCount}</span>
        <span className="muted">
          {liveSelections
            ? copy.publishedStateComesFromTheConverged
            : copy.openQuickConnectToCheckThe}
        </span>
      </div>
      {(initialRow || initialModel) && !restored && !connectModel && <p role="status">{copy.reselectRoute}</p>}
      <div className="overflow-x-auto">
        <table className="w-full min-w-[960px] text-left text-sm">
          <thead>
            <tr className="border-b border-slate-200 text-xs font-semibold tracking-wide text-slate-500 uppercase">
              <th className="py-2 pr-3">{copy.model}</th>
              <th className="py-2 pr-3">{copy.state}</th>
              <th className="py-2 pr-3">{copy.operation}</th>
              <th className="py-2 pr-3">{copy.poolsWeights}</th>
              <th className="py-2 pr-3">{copy.l1Policy}</th>
              <th className="py-2">{copy.actions}</th>
            </tr>
          </thead>
          <tbody>
            {groups.map((group) => (
              <ModelGroupRows
                key={group.key}
                group={group}
                applied={applied}
                onConnect={setConnectModel}
                onOpenPlayground={onOpenPlayground}
              />
            ))}
          </tbody>
        </table>
      </div>
      {groups.length === 0 ? <p className="muted text-sm">{copy.noModelRoutesInTheSnapshot}</p> : null}
      <QuickConnectDrawer client={client} key={JSON.stringify(connectModel)}
        row={connectModel}
        verified={connectModel ? applied(connectModel) : undefined}
        onVerify={record}
        dataBaseUrl={dataBaseUrl ?? defaultDataBaseUrl()}
        onClose={() => setConnectModel(null)}
        onOpenPlayground={onOpenPlayground}
      />
    </div>
  )
}

function ModelGroupRows({
  group,
  applied,
  onConnect,
  onOpenPlayground,
}: {
  group: ModelGroup
  applied: (row: ModelRow) => boolean | undefined
  onConnect: (row: ModelRow) => void
  onOpenPlayground?: (row: ModelRow) => void
}) {
  const copy = modelsCopy[useI18n().locale]
  return (
    <>
      <tr className="border-b border-slate-200 bg-slate-50" data-testid={`models-hub-group-${group.namespace}-${group.entryId}`}>
        <td colSpan={6} className="py-2 pr-3 text-xs font-semibold text-slate-700 [[data-theme=dark]_&]:text-slate-300">
          <span className="font-mono">{group.namespace}</span> / <span className="font-mono">{group.entryId}</span>
          {group.entryHost ? <span className="muted ml-2 font-normal">{group.entryHost}</span> : null}
        </td>
      </tr>
      {group.rows.map((row) => (
        <tr key={`${row.namespace}/${row.entryId}/${row.routeName}/${row.model}`} className="border-b border-slate-100" data-testid={`model-row-${row.model}`}>
          <td className="py-2 pr-3 font-mono text-xs">{row.model}</td>
          <td className="py-2 pr-3">
            <span className={`badge ${applied(row) ? 'badge-ready' : 'badge-pending'}`} data-testid={`model-state-${row.model}`}>
              {applied(row) === undefined ? copy.unverified : applied(row) ? copy.applied : copy.draft}
            </span>
          </td>
          <td className="py-2 pr-3 font-mono text-xs">{row.operationId || '—'}</td>
          <td className="py-2 pr-3 text-xs">
            {row.pools.length ? (
              <div className="flex flex-wrap gap-1">
                {row.pools.map((target) => (
                  <span key={`${target.pool}-${target.weight}`} className="rounded-md bg-slate-100 px-1.5 py-0.5 font-mono">
                    {target.pool} · {target.weight}{target.weight === 0 ? ' (failover)' : ''}
                  </span>
                ))}
              </div>
            ) : '—'}
          </td>
          <td className="py-2 pr-3 text-xs">
            {row.l1Summary.length ? <span className="muted">{row.l1Summary.join(' · ')}</span> : <span className="muted">{copy.default}</span>}
          </td>
          <td className="py-2">
            <div className="flex flex-wrap gap-2">
              <button type="button" className="btn btn-secondary text-xs" data-testid={`quick-connect-${row.model}`} onClick={() => onConnect(row)}>
                {copy.quickConnect}
              </button>
              {!protocolFromOperation(row.operationId) ? <span className="muted text-xs">{copy.unsupported}</span> : onOpenPlayground ? (
                <button
                  type="button"
                  className="btn btn-ghost text-xs"
                  data-testid={`try-in-playground-${row.model}`}
                  onClick={() => onOpenPlayground(row)}
                >
                  {copy.tryInPlayground}
                </button>
              ) : null}
            </div>
          </td>
        </tr>
      ))}
    </>
  )
}

export function aggregateModelGroups(
  entries: Entry[],
  routes: ModelRoute[],
  status?: Status | null,
  liveSelections?: ResourceSelection[] | null,
): ModelGroup[] {
  const lookup = liveSelections ? selectionLookup(liveSelections) : undefined
  const byGroup = new Map(getReleaseGroups(status).map(g => [g.releaseGroup, g]))
  const entryByKey = new Map(entries.map((entry) => [`${entry.meta.namespace}/${entry.meta.name}`, entry]))
  const groups = new Map<string, ModelGroup>()
  for (const route of routes) {
    const namespace = route.meta.namespace
    const entryId = route.entryId
    const key = `${namespace}/${entryId}`
    const entry = entryByKey.get(key)
    const group = byGroup.get(entry?.spec.releaseGroup ?? '')
    const row: ModelRow = {
      namespace,
      model: route.spec.model ?? route.spec.routeKey ?? route.meta.name,
      routeKey: route.spec.routeKey ?? route.meta.name,
      routeName: route.meta.name,
      entryId,
      entryHost: entry?.spec.host,
      listener: entry?.spec.listener,
      prefix: entry?.spec.pathPrefix,
      entryRevision: entry?.meta.revision,
      authentication: entry?.spec.primaryAuth?.active,
      committedRevision: group?.desiredRevision,
      releaseGroup: entry?.spec.releaseGroup,
      pools: (route.spec.targets ?? []).map((target) => ({ pool: target.pool, weight: target.weight })),
      operationId: route.spec.operationId,
      l1Summary: summarizeL1(route),
      revision: route.meta.revision,
    }
    if (lookup && byGroup.size === 1 && group?.desiredRevision && group.converged === true) {
      row.published = lookup(row)
    }
    const existing = groups.get(key)
    if (existing) existing.rows.push(row)
    else groups.set(key, { key, namespace, entryId, entryHost: entry?.spec.host, rows: [row] })
  }
  return [...groups.values()]
    .map((group) => ({ ...group, rows: group.rows.sort((a, b) => a.model.localeCompare(b.model)) }))
    .sort((a, b) => a.key.localeCompare(b.key))
}

function summarizeL1(route: ModelRoute): string[] {
  const pipeline = route.spec.l1Pipeline ?? {}
  const summary: string[] = []
  for (const stage of L1_STAGES) {
    const mounts = pipeline[stage] ?? []
    for (const mount of mounts) {
      if (mount?.active) summary.push(`${stage}:${mount.active}`)
    }
  }
  for (const mount of route.spec.requestAdmitPipeline ?? []) {
    if (mount?.active) summary.push(`requestAdmit:${mount.active}`)
  }
  return summary.slice(0, 6)
}
