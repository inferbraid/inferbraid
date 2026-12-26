import { useFormCopy } from './formCopy'
import { useCallback, useMemo, useState, type ReactNode } from 'react'
import {
  ChevronRight, LoaderCircle, Plus, RefreshCw, Route, Search,
} from 'lucide-react'
import type { AdminClient } from '../api/client'
import type {
  BackendPool, BuiltinPluginInfo, ListedResource, ModelRoute, ProbeUpstreamRequest,
  ProbeUpstreamResponse, ResourceKind, Status,
} from '../api/types'
import type { NewResource, NewResourceKind } from '../lib/createResource'
import { namesInNamespace } from '../lib/catalog'
import { getReleaseGroups } from '../lib/release'
import { providerPresets, type ProviderPreset } from '../lib/providerPresets'
import { resourceKindLabels } from '../lib/resourceKey'
import { CreateResourceDialog } from './CreateResourceDialog'
import { EditorDialog } from './EditorDialog'
import { PolicyWizard } from './PolicyWizard'
import { ResourceTable } from './common/ResourceTable'
import { findResourceReferences, poolKind, routeEntryId, type ResourceReference } from './common/references'
import { ModelSyncDialog, type ModelSyncDraft } from './pools/ModelSyncDialog'
import { PoolRowActions, type PoolProbeState } from './pools/PoolRowActions'
import { ProviderPresetDialog } from './pools/ProviderPresetDialog'
import type { WorkspaceView } from './SideNav'

const guides: Record<ResourceKind, { body: string; next?: { view: WorkspaceView; label: string } }> = {
  credential: {
    body: 'Write the Authorization value this gateway sends to the model provider. It is write-only, and it is not the key your callers use.',
    next: { view: 'pool', label: 'Next: backend pool' },
  },
  pool: {
    body: 'Where inference is sent. Use External API for one upstream base URL (no L2). Use Self-hosted for multiple endpoints and L2 plugins.',
    next: { view: 'entry', label: 'Next: entry' },
  },
  entry: {
    body: 'The host callers use. Anonymous skips the caller check. An API key here is the caller secret, checked before routing. It is not the upstream credential.',
    next: { view: 'route', label: 'Next: model route' },
  },
  route: {
    body: 'This is the routing policy. The model name is what callers send, and the pool is where that model goes. Weight 0 is only a fallback.',
    next: { view: 'publish', label: 'Next: publish' },
  },
  plugin: {
    body: 'Built-in plugins are loaded dynamically from the gateway (/admin/v1/plugins). External plugin versions registered with Admin appear in the table below.',
  },
}

export interface ResourceWorkspaceProps {
  view: ResourceKind
  resources: ListedResource[]
  canWrite?: boolean
  canDelete?: boolean
  catalogLocked?: boolean
  builtinPlugins?: BuiltinPluginInfo[]
  status: Status
  selectedKey?: string
  selectedResource?: ListedResource
  refreshing: boolean
  onRefresh: () => void
  onCreate: (resource: NewResource) => Promise<void>
  onSelect: (resource: ListedResource) => void
  onCloseInspector?: () => void
  onDeleteRequest: (resource: ListedResource) => void
  /** Optional: App can forward local dependency references to DeleteConfirm. */
  onDeleteRequestWithReferences?: (resource: ListedResource, references: ResourceReference[]) => void
  onOpenView: (view: WorkspaceView) => void
  loading: boolean
  error?: string
  /** Enables the pool probe / sync row actions and the model sync writer. */
  client?: AdminClient
  onProbeUpstream?: (namespace: string, request: ProbeUpstreamRequest) => Promise<ProbeUpstreamResponse>
  canSync?: boolean
  onSyncModels?: (drafts: ModelSyncDraft[]) => Promise<void>
  /** Optional authoritative declarations for accurate references and kinds. */
  pools?: BackendPool[]
  routes?: ModelRoute[]
  children?: ReactNode
}

export function ResourceWorkspace({
  view, resources, canWrite = true, canDelete = true, canSync = true, catalogLocked, builtinPlugins = [], status, selectedKey, selectedResource, refreshing, onRefresh, onCreate, onSelect,
  onCloseInspector, onDeleteRequest, onDeleteRequestWithReferences, onOpenView, loading, error, client,
  onProbeUpstream, onSyncModels, pools, routes, children,
}: ResourceWorkspaceProps) {
  const { copy } = useFormCopy()
  const [queryState, setQueryState] = useState<{ view: ResourceWorkspaceProps['view']; text: string }>({
    view, text: '',
  })
  // Deriving the active query from the selected view resets the filter without
  // a state update in an effect.
  const query = queryState.view === view ? queryState.text : ''
  function setQuery(text: string) {
    setQueryState({ view, text })
  }
  const [creating, setCreating] = useState<NewResourceKind | null>(null)
  const [creatingEntryId, setCreatingEntryId] = useState<string | undefined>()
  const [wizard, setWizard] = useState(false)
  const [preset, setPreset] = useState<{ value?: ProviderPreset } | null>(null)
  const [syncTarget, setSyncTarget] = useState<{ namespace: string; name: string; models: string[] } | null>(null)
  const [probes, setProbes] = useState<Record<string, PoolProbeState>>({})
  const [routeFilter, setRouteFilter] = useState('')
  const groups = getReleaseGroups(status)
  const groupNames = groups.map((group) => group.releaseGroup)

  const probeUpstream = useCallback((namespace: string, request: ProbeUpstreamRequest) => {
    if (onProbeUpstream) return onProbeUpstream(namespace, request)
    if (client) return client.probeUpstream(namespace, request)
    return Promise.reject(new Error(copy("Probe is not available without an Admin client.")))
  }, [onProbeUpstream, client, copy])
  const probeAvailable = Boolean(onProbeUpstream || client)

  const openCreate = useCallback((kind: NewResourceKind, entryId?: string) => {
    setCreatingEntryId(entryId)
    setCreating(kind)
  }, [])

  const openViewWithRouteFilter = useCallback((entryId: string) => {
    setRouteFilter(entryId)
    onOpenView('route')
  }, [onOpenView])

  function deleteRequest(resource: ListedResource) {
    const references = findResourceReferences(resource, { resources, pools, routes })
    if (onDeleteRequestWithReferences) onDeleteRequestWithReferences(resource, references)
    else onDeleteRequest(resource)
  }

  const probePool = useCallback((resource: ListedResource) => {
    const key = `${resource.meta.namespace}/${resource.meta.name}`
    setProbes((prev) => ({ ...prev, [key]: { ...prev[key], loading: true, error: undefined } }))
    void probeUpstream(resource.meta.namespace, { poolName: resource.meta.name })
      .then((result) => setProbes((prev) => ({ ...prev, [key]: { loading: false, result } })))
      .catch((err) => setProbes((prev) => ({
        ...prev,
        [key]: { loading: false, error: err instanceof Error ? err.message : copy("Probe failed") },
      })))
  }, [probeUpstream, copy])

  const rowExtras = useMemo<((resource: ListedResource) => ReactNode) | undefined>(() => {
    if (catalogLocked) return undefined
    if (view === 'pool' && probeAvailable) {
      return (resource) => {
        const key = `${resource.meta.namespace}/${resource.meta.name}`
        const detailed = pools?.find((pool) =>
          pool.meta.namespace === resource.meta.namespace && pool.meta.name === resource.meta.name)
        const external = (detailed?.spec.kind ?? poolKind(resource)) === 'external'
        const state = probes[key]
        return (
          <PoolRowActions
            resource={resource}
            external={external}
            syncAllowed={canSync}
            probe={state}
            onProbe={() => probePool(resource)}
            onSync={() => setSyncTarget({
              namespace: resource.meta.namespace,
              name: resource.meta.name,
              models: state?.result?.models ?? [],
            })}
            onEdit={() => onSelect(resource)}
          />
        )
      }
    }
    if (view === 'entry' && canSync) {
      return (resource) => {
        const count = (routes ?? []).filter((route) =>
          route.meta.namespace === resource.meta.namespace && route.entryId === resource.meta.name).length
        const fallback = resources.filter((row) => row.kind === 'route' &&
          row.meta.namespace === resource.meta.namespace && routeEntryId(row) === resource.meta.name).length
        const total = count || fallback
        return (
          <div className="stack gap-1 text-xs" data-testid={`entry-row-related-${resource.meta.name}`}>
            <button
              type="button"
              className="badge badge-neutral w-fit"
              data-testid={`entry-routes-badge-${resource.meta.name}`}
              onClick={() => openViewWithRouteFilter(resource.meta.name)}
            >
              {total} {total === 1 ? copy('route') : copy('routes')}
            </button>
            <button
              type="button"
              className="btn py-1 text-xs"
              data-testid={`entry-add-route-${resource.meta.name}`}
              onClick={() => openCreate('route', resource.meta.name)}
            >
              {copy("Add route")}
            </button>
          </div>
        )
      }
    }
    return undefined
  }, [catalogLocked, canSync, view, probeAvailable, pools, routes, resources, probes, onSelect, openCreate, openViewWithRouteFilter, probePool, copy])

  return (
    <>
      <KindPage
        kind={view}
        canWrite={canWrite}
        canDelete={canDelete}
        catalogLocked={catalogLocked}
        resources={resources}
        builtinPlugins={builtinPlugins}
        routes={routes}
        query={query}
        onQuery={setQuery}
        selectedKey={selectedKey}
        selectedResource={selectedResource}
        refreshing={refreshing}
        onRefresh={onRefresh}
        onCreate={() => { if (view !== 'plugin') openCreate(view) }}
        onOpenPreset={(value) => setPreset({ value })}
        onSelect={onSelect}
        onCloseInspector={onCloseInspector}
        onDeleteRequest={deleteRequest}
        onOpenView={onOpenView}
        loading={loading}
        error={error}
        rowExtras={rowExtras}
        routeFilter={routeFilter}
        onRouteFilter={setRouteFilter}
      >
        {children}
      </KindPage>
      {creating ? (
        <CreateResourceDialog
          resources={resources}
          groups={groupNames}
          builtinPlugins={builtinPlugins}
          initialKind={creating}
          initialEntryId={creatingEntryId}
          onClose={() => { setCreating(null); setCreatingEntryId(undefined) }}
          onCreate={async (resource) => {
            await onCreate(resource)
            setQuery('')
            setCreating(null)
            setCreatingEntryId(undefined)
            onOpenView(resource.kind)
          }}
        />
      ) : null}
      {preset ? (
        <ProviderPresetDialog
          resources={resources}
          builtinPlugins={builtinPlugins}
          initialPreset={preset.value}
          onClose={() => setPreset(null)}
          onCreate={async (resource) => {
            await onCreate(resource)
            setQuery('')
            setPreset(null)
            onOpenView('pool')
          }}
        />
      ) : null}
      {syncTarget ? (
        <ModelSyncDialog
          namespace={syncTarget.namespace}
          poolName={syncTarget.name}
          models={syncTarget.models}
          entries={namesInNamespace(resources, 'entry', syncTarget.namespace)}
          routes={resources.filter((item) => item.kind === 'route')}
          client={client}
          onSyncModels={onSyncModels}
          onOpenView={onOpenView}
          onClose={() => setSyncTarget(null)}
        />
      ) : null}
      {wizard ? (
        <PolicyWizard
          resources={resources}
          groups={groupNames}
          builtinPlugins={builtinPlugins}
          onClose={() => setWizard(false)}
          onGoPublish={() => onOpenView('publish')}
          onCreate={async (resource) => {
            await onCreate(resource)
          }}
        />
      ) : null}
    </>
  )
}

function KindPage({
  kind, resources, canWrite, canDelete, catalogLocked, builtinPlugins, routes, query, onQuery, selectedKey, selectedResource, refreshing, onRefresh, onCreate,
  onOpenPreset, onSelect, onCloseInspector, onDeleteRequest, onOpenView, loading, error, children, rowExtras,
  routeFilter, onRouteFilter,
}: {
  kind: ResourceKind
  resources: ListedResource[]
  canWrite?: boolean
  canDelete?: boolean
  catalogLocked?: boolean
  builtinPlugins: BuiltinPluginInfo[]
  routes?: ModelRoute[]
  query: string
  onQuery: (query: string) => void
  selectedKey?: string
  selectedResource?: ListedResource
  refreshing: boolean
  onRefresh: () => void
  onCreate: () => void
  onOpenPreset: (preset: ProviderPreset) => void
  onSelect: (resource: ListedResource) => void
  onCloseInspector?: () => void
  onDeleteRequest: (resource: ListedResource) => void
  onOpenView: (view: WorkspaceView) => void
  loading: boolean
  error?: string
  children?: ReactNode
  rowExtras?: (resource: ListedResource) => ReactNode
  routeFilter: string
  onRouteFilter: (value: string) => void
}) {
  const { copy, known, zh } = useFormCopy()
  const search = query.trim().toLowerCase()
  const byKind = resources.filter((resource) => resource.kind === kind)
  const visible = byKind.filter((resource) => {
    const name = `${resource.meta.namespace}/${resource.displayName ?? resource.meta.name}`
    if (!name.toLowerCase().includes(search)) return false
    if (kind === 'route' && routeFilter) {
      const detailed = routes?.find((route) =>
        route.meta.namespace === resource.meta.namespace && route.meta.name === resource.meta.name)
      return (detailed?.entryId ?? routeEntryId(resource)) === routeFilter
    }
    return true
  })
  const guide = guides[kind]
  const canCreate = canWrite && kind !== 'plugin' && (!catalogLocked || kind === 'credential')
  const label = known(resourceKindLabels[kind])!.toLowerCase()
  const entryNames = Array.from(new Set(kind === 'route'
    ? resources.filter((item) => item.kind === 'entry').map((item) => item.meta.name)
    : [])).sort()

  return (
    <div className="stack gap-5">
      <section className="panel panel-body" data-testid={`guide-${kind}`}>
        <p>{known(guide.body)}</p>
        {guide.next ? (
          <button type="button" className="btn" onClick={() => onOpenView(guide.next!.view)}>
            {known(guide.next.label)} <ChevronRight size={15} aria-hidden="true" />
          </button>
        ) : null}
      </section>
      {kind === 'pool' && canCreate ? (
        <section className="panel panel-body" data-testid="provider-presets">
          <h2 className="text-base font-semibold">{copy("Provider presets")}</h2>
          <p className="muted text-xs">{copy("Front-end templates only. Each opens a prefilled new-pool EditorDialog and saves a standard BackendPoolSpec draft.")}</p>
          <div className="flex flex-wrap gap-2">
            {providerPresets.map((item) => (
              <button
                key={item.id}
                type="button"
                className="btn"
                title={known(item.description)}
                data-testid={`provider-preset-${item.id}`}
                onClick={() => onOpenPreset(item)}
              >
                {known(item.label)}
              </button>
            ))}
          </div>
        </section>
      ) : null}
      {kind === 'plugin' && !catalogLocked ? (
        <BuiltinPluginsSection plugins={builtinPlugins} refreshing={refreshing} onRefresh={onRefresh} />
      ) : null}
      <section className="panel min-w-0 overflow-hidden" aria-labelledby="inventory-title" aria-busy={refreshing}>
        <div className="p-4 sm:p-5">
          <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
            <h2 id="inventory-title">{kind === 'plugin' ? copy("Registered external plugin versions") : known(resourceKindLabels[kind])}</h2>
            <div className="flex flex-wrap gap-2">
              <button type="button" className="btn" disabled={refreshing} onClick={onRefresh}>
                <RefreshCw size={15} className={refreshing ? 'motion-safe:animate-spin' : undefined} aria-hidden="true" />
                {refreshing ? copy("Refreshing…") : copy("Refresh")}
              </button>
              {canCreate ? (
                <button type="button" className="btn btn-primary" onClick={onCreate} data-testid="new-resource">
                  <Plus size={16} aria-hidden="true" /> {copy("New")} {label}
                </button>
              ) : null}
            </div>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <div className="relative min-w-[200px] flex-1">
              <Search size={16} className="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-slate-500" aria-hidden="true" />
              <input
                type="search"
                aria-label={copy("Search {0}s", label)}
                placeholder={copy("Search namespace or name")}
                className="pl-9"
                value={query}
                onChange={(event) => onQuery(event.target.value)}
              />
            </div>
            {kind === 'route' ? (
              <select
                aria-label={copy("Filter routes by entry")}
                className="w-auto min-w-[160px]"
                data-testid="route-entry-filter"
                value={routeFilter}
                onChange={(event) => onRouteFilter(event.target.value)}
              >
                <option value="">{copy("All entries")}</option>
                {entryNames.map((entry) => <option key={entry} value={entry}>{entry}</option>)}
              </select>
            ) : null}
          </div>
          <p className="muted mt-2 text-xs tabular-nums" aria-live="polite">
            {visible.length} {copy("of")} {byKind.length} {label}{zh || byKind.length === 1 ? '' : 's'} {copy("shown")}{routeFilter && kind === 'route' ? copy(" · entry {0}", routeFilter) : ''}
          </p>
        </div>
        {visible.length ? (
          <ResourceTable
            resources={visible}
            selectedKey={selectedKey}
            hideKind
            onSelect={onSelect}
            onDeleteRequest={canDelete ? onDeleteRequest : undefined}
            rowExtras={rowExtras}
          />
        ) : (
          <div className="empty-state border-t border-slate-200">
            <Route size={22} className="text-slate-500" aria-hidden="true" />
            <p className="font-semibold">{byKind.length ? copy("No matching resources") : copy("No {0}s yet", label)}</p>
            <p className="muted max-w-sm text-sm">
              {byKind.length
                ? copy("Try another name.")
                : kind === 'route'
                  ? copy("A model route is the routing policy. Create an entry and a pool first, or use Add routing policy on Overview.")
                  : canCreate
                    ? copy("Create a {0}, then publish before it affects callers.", label)
                    : copy("Plugin versions appear when registered with Admin.")}
            </p>
            {query ? (
              <button type="button" className="btn mt-2" onClick={() => onQuery('')}>{copy("Clear search")}</button>
            ) : canCreate ? (
              <button type="button" className="btn btn-primary mt-2" onClick={onCreate}>
                <Plus size={16} aria-hidden="true" /> {copy("New")} {label}
              </button>
            ) : null}
          </div>
        )}
      </section>
      {selectedKey ? (
        <EditResourceDialog
          kind={kind}
          selectedKey={selectedKey}
          resource={selectedResource}
          loading={loading}
          error={error}
          onClose={() => onCloseInspector?.()}
        >
          {children}
        </EditResourceDialog>
      ) : null}
    </div>
  )
}

function EditResourceDialog({
  kind, selectedKey, resource, loading, error, onClose, children,
}: {
  kind: ResourceKind
  selectedKey: string
  resource?: ListedResource
  loading: boolean
  error?: string
  onClose: () => void
  children?: ReactNode
}) {
  const { copy, known } = useFormCopy()
  const subtitle = resource
    ? copy("{0}/{1} · Changes stay drafts until you publish.", resource.meta.namespace, resource.displayName ?? resource.meta.name)
    : copy("Changes stay drafts until you publish.")

  return (
    <EditorDialog
      open
      wide
      busy={loading}
      title={copy("Edit {0}", known(resourceKindLabels[kind])!.toLowerCase())}
      subtitle={subtitle}
      titleId="inspector-title"
      testId="edit-resource-dialog"
      onClose={onClose}
    >
      {loading ? (
        <div className="empty-state" role="status">
          <LoaderCircle size={21} className="text-accent motion-safe:animate-spin" aria-hidden="true" />
          <p className="muted">{copy("Loading resource…")}</p>
        </div>
      ) : error ? (
        <p className="error" role="alert">{error}</p>
      ) : (
        <div className="min-w-0" key={selectedKey}>{children}</div>
      )}
    </EditorDialog>
  )
}

function BuiltinPluginsSection({
  plugins,
  refreshing,
  onRefresh,
}: {
  plugins: BuiltinPluginInfo[]
  refreshing: boolean
  onRefresh: () => void
}) {
  const [filter, setFilter] = useState<'all' | 'publishable' | 'registered'>('all')
  const [category, setCategory] = useState<string>('all')
  const [search, setSearch] = useState('')

  const categories = [...new Set(plugins.map((p) => p.category))].sort()
  const publishableCount = plugins.filter((p) => p.publishable).length
  const registeredCount = plugins.length - publishableCount

  const visible = plugins.filter((p) => {
    if (filter === 'publishable' && !p.publishable) return false
    if (filter === 'registered' && p.publishable) return false
    if (category !== 'all' && p.category !== category) return false
    const q = search.trim().toLowerCase()
    if (!q) return true
    return `${p.key} ${p.name} ${p.category} ${p.stages?.join(' ') ?? ''} ${p.note ?? ''}`.toLowerCase().includes(q)
  })

  return (
    <section className="panel min-w-0 overflow-hidden" aria-labelledby="builtin-plugins-title" data-testid="builtin-plugins-section">
      <div className="p-4 sm:p-5">
        <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
          <div>
            <h2 id="builtin-plugins-title">Built-in plugins</h2>
            <p className="muted mt-0.5 text-xs">
              Live catalog from <code>GET /admin/v1/plugins</code> — {plugins.length} total ({publishableCount} publishable, {registeredCount} registered only).
            </p>
          </div>
          <div className="actions">
            <button type="button" className="btn" onClick={onRefresh} disabled={refreshing}>
              <RefreshCw size={15} className={refreshing ? 'motion-safe:animate-spin' : ''} aria-hidden="true" /> Refresh
            </button>
          </div>
        </div>

        <div className="mb-3 flex flex-wrap items-center gap-2">
          <div className="inline-flex rounded-lg border border-slate-200 bg-slate-50 p-0.5 text-xs">
            {([
              ['all', `All (${plugins.length})`],
              ['publishable', `Publishable (${publishableCount})`],
              ['registered', `Registered (${registeredCount})`],
            ] as const).map(([value, label]) => (
              <button
                key={value}
                type="button"
                className={`rounded-md px-2.5 py-1 font-medium transition-colors ${
                  filter === value
                    ? 'bg-white text-slate-950 shadow-xs'
                    : 'text-slate-600 hover:text-slate-900'
                }`}
                onClick={() => setFilter(value)}
              >
                {label}
              </button>
            ))}
          </div>
          <select
            aria-label="Filter built-in plugins by category"
            className="w-auto min-w-[140px] py-1.5 text-xs"
            value={category}
            onChange={(e) => setCategory(e.target.value)}
          >
            <option value="all">All categories</option>
            {categories.map((cat) => (
              <option key={cat} value={cat}>{cat}</option>
            ))}
          </select>
          <div className="relative min-w-[180px] flex-1">
            <Search size={14} className="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-slate-400" aria-hidden="true" />
            <input
              type="search"
              className="py-1.5 pl-8 text-xs"
              placeholder="Search built-in plugin…"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              aria-label="Search built-in plugins"
            />
          </div>
        </div>
      </div>

      {visible.length === 0 ? (
        <div className="border-t border-slate-200 p-6 text-center">
          <p className="muted">No built-in plugins match the current filter.</p>
        </div>
      ) : (
        <div className="overflow-x-auto border-t border-slate-200">
          <table className="w-full border-collapse text-left text-sm">
            <thead>
              <tr className="border-b border-slate-200 bg-slate-50/80 text-xs font-semibold uppercase tracking-wide text-slate-500">
                <th className="px-4 py-2.5">Plugin</th>
                <th className="px-4 py-2.5">Category</th>
                <th className="px-4 py-2.5">Stages</th>
                <th className="px-4 py-2.5">Status</th>
                <th className="px-4 py-2.5">Notes</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-slate-200">
              {visible.map((plugin) => (
                <tr key={plugin.key} className="hover:bg-slate-50/60">
                  <td className="px-4 py-2.5 font-mono text-xs font-medium text-slate-900">{plugin.key}</td>
                  <td className="px-4 py-2.5 text-xs text-slate-700">{plugin.category}</td>
                  <td className="px-4 py-2.5">
                    <div className="flex flex-wrap gap-1">
                      {(plugin.stages && plugin.stages.length > 0) ? plugin.stages.map((stage) => (
                        <span key={stage} className="rounded bg-slate-100 px-1.5 py-0.5 font-mono text-[11px] text-slate-700">
                          {stage}
                        </span>
                      )) : <span className="muted text-xs">—</span>}
                    </div>
                  </td>
                  <td className="px-4 py-2.5">
                    <span className={`badge ${plugin.publishable ? 'badge-active' : 'badge-pending'}`}>
                      {plugin.publishable ? 'Publishable' : 'Registered'}
                    </span>
                  </td>
                  <td className="px-4 py-2.5 text-xs text-slate-600">{plugin.note || '—'}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  )
}
