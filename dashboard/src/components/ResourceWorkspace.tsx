import { useEffect, useRef, useState, type ReactNode } from 'react'
import {
  ChevronRight, LoaderCircle, Plus, RefreshCw, Route, Search, WandSparkles, X,
} from 'lucide-react'
import type { BuiltinPluginInfo, ListedResource, ResourceKind, Status } from '../api/types'
import type { NewResource, NewResourceKind } from '../lib/createResource'
import { getReleaseGroups } from '../lib/release'
import { resourceKindLabels } from '../lib/resourceKey'
import { CreateResourceDialog } from './CreateResourceDialog'
import { PolicyWizard } from './PolicyWizard'
import { ResourceList } from './ResourceList'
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

const setupSteps: { view: WorkspaceView; title: string; body: string; kind?: ResourceKind }[] = [
  { view: 'credential', kind: 'credential', title: 'Upstream credential', body: 'Optional. The secret this gateway sends to the model provider.' },
  { view: 'pool', kind: 'pool', title: 'Backend pool', body: 'The upstream URL, or several endpoints for a self-hosted model.' },
  { view: 'entry', kind: 'entry', title: 'Entry', body: 'The host callers use, and their API key if you require one.' },
  { view: 'route', kind: 'route', title: 'Model route', body: 'The policy: which model name goes to which pool.' },
  { view: 'publish', title: 'Publish', body: 'Preview locks these drafts. Publish is what makes them live.' },
]

interface ResourceWorkspaceProps {
  view: 'overview' | ResourceKind
  resources: ListedResource[]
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
  onOpenView: (view: WorkspaceView) => void
  loading: boolean
  error?: string
  children?: ReactNode
}

export function ResourceWorkspace({
  view, resources, builtinPlugins = [], status, selectedKey, selectedResource, refreshing, onRefresh, onCreate, onSelect,
  onCloseInspector, onDeleteRequest, onOpenView, loading, error, children,
}: ResourceWorkspaceProps) {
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
  const [wizard, setWizard] = useState(false)
  const groups = getReleaseGroups(status)
  const groupNames = groups.map((group) => group.releaseGroup)

  return (
    <>
      {view === 'overview' ? (
        <Overview
          resources={resources}
          groups={groups}
          onOpenView={onOpenView}
          onWizard={() => setWizard(true)}
        />
      ) : (
        <KindPage
          kind={view}
          resources={resources}
          builtinPlugins={builtinPlugins}
          query={query}
          onQuery={setQuery}
          selectedKey={selectedKey}
          selectedResource={selectedResource}
          refreshing={refreshing}
          onRefresh={onRefresh}
          onCreate={() => { if (view !== 'plugin') setCreating(view) }}
          onSelect={onSelect}
          onCloseInspector={onCloseInspector}
          onDeleteRequest={onDeleteRequest}
          onOpenView={onOpenView}
          loading={loading}
          error={error}
        >
          {children}
        </KindPage>
      )}
      {creating ? (
        <CreateResourceDialog
          resources={resources}
          groups={groupNames}
          initialKind={creating}
          onClose={() => setCreating(null)}
          onCreate={async (resource) => {
            await onCreate(resource)
            setQuery('')
            setCreating(null)
            onOpenView(resource.kind)
          }}
        />
      ) : null}
      {wizard ? (
        <PolicyWizard
          resources={resources}
          groups={groupNames}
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

function Overview({
  resources, groups, onOpenView, onWizard,
}: {
  resources: ListedResource[]
  groups: ReturnType<typeof getReleaseGroups>
  onOpenView: (view: WorkspaceView) => void
  onWizard: () => void
}) {
  const count = (kind: ResourceKind) => resources.filter((resource) => resource.kind === kind).length
  return (
    <div className="stack gap-5" data-testid="overview">
      <section className="panel panel-body" data-testid="policy-guide">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="min-w-0 max-w-2xl">
            <p className="eyebrow text-accent">Recommended order</p>
            <h2 className="mt-1">Credential, pool, entry, route, then publish</h2>
            <p className="muted mt-1">
              Each menu on the left is one kind of draft. Saving never changes live traffic.
              The wizard creates the four drafts in order if you are setting up a route for the first time.
            </p>
          </div>
          <button type="button" className="btn btn-primary" data-testid="open-policy-wizard" onClick={onWizard}>
            <WandSparkles size={16} aria-hidden="true" /> Add routing policy
          </button>
        </div>
      </section>

      <ol className="grid gap-3 md:grid-cols-2 xl:grid-cols-3">
        {setupSteps.map((step, index) => (
          <li key={step.view}>
            <button type="button" className="panel h-full w-full p-4 text-left hover:border-indigo-200" onClick={() => onOpenView(step.view)}>
              <span className="text-xs font-semibold tracking-wide text-slate-500 uppercase">{index + 1}</span>
              <span className="mt-1 flex items-center justify-between gap-2">
                <span className="font-semibold text-slate-950">{step.title}</span>
                <ChevronRight size={16} className="text-slate-400" aria-hidden="true" />
              </span>
              <span className="muted mt-1 block text-sm">{step.body}</span>
              {step.kind ? (
                <span className="mt-3 inline-flex rounded-md bg-slate-100 px-2 py-0.5 text-xs font-medium text-slate-600 tabular-nums">
                  {count(step.kind)} saved
                </span>
              ) : null}
            </button>
          </li>
        ))}
      </ol>

      <section className="panel panel-body" data-testid="lifecycle-strip" aria-label="Configuration lifecycle">
        <h2>What “saved” and “live” mean</h2>
        <ol className="mt-3 grid gap-3 md:grid-cols-3">
          <li className="rounded-lg border border-slate-200 p-3">
            <p className="text-xs font-semibold tracking-wide text-slate-500 uppercase">Drafts</p>
            <p className="mt-1 font-medium">{resources.length} declaration{resources.length === 1 ? '' : 's'}</p>
            <p className="muted mt-1 text-xs">Stored by Admin. Callers still hit the previous live plan. Only an Observer mounted on an Entry emits access logs asynchronously; with no Observer there is no access log.</p>
          </li>
          <li className="rounded-lg border border-slate-200 p-3">
            <p className="text-xs font-semibold tracking-wide text-slate-500 uppercase">Candidate</p>
            <p className="mt-1 font-medium">Preview, then publish</p>
            <p className="muted mt-1 text-xs">Preview locks one set of drafts. Publish warms that set before it can serve.</p>
          </li>
          <li className="rounded-lg border border-slate-200 p-3">
            <p className="text-xs font-semibold tracking-wide text-slate-500 uppercase">Live plan</p>
            {groups.length === 0 ? <p className="muted mt-1 text-sm">No release group reported yet.</p> : groups.map((group) => (
              <p className="mt-1 text-sm" key={group.releaseGroup}>
                <span className="font-medium">{group.releaseGroup}</span>{' '}
                <span className={`badge ${group.converged ? 'badge-ready' : 'badge-pending'}`}>{group.converged ? 'Converged' : 'Not converged'}</span>
                <span className="muted mt-1 block text-xs">
                  Desired {group.desiredRevision ? <code>{group.desiredRevision}</code> : 'none yet'}
                </span>
              </p>
            ))}
          </li>
        </ol>
      </section>
    </div>
  )
}

function KindPage({
  kind, resources, builtinPlugins, query, onQuery, selectedKey, selectedResource, refreshing, onRefresh, onCreate, onSelect,
  onCloseInspector, onDeleteRequest, onOpenView, loading, error, children,
}: {
  kind: ResourceKind
  resources: ListedResource[]
  builtinPlugins: BuiltinPluginInfo[]
  query: string
  onQuery: (query: string) => void
  selectedKey?: string
  selectedResource?: ListedResource
  refreshing: boolean
  onRefresh: () => void
  onCreate: () => void
  onSelect: (resource: ListedResource) => void
  onCloseInspector?: () => void
  onDeleteRequest: (resource: ListedResource) => void
  onOpenView: (view: WorkspaceView) => void
  loading: boolean
  error?: string
  children?: ReactNode
}) {
  const search = query.trim().toLowerCase()
  const byKind = resources.filter((resource) => resource.kind === kind)
  const visible = byKind.filter((resource) => {
    const name = `${resource.meta.namespace}/${resource.displayName ?? resource.meta.name}`
    return name.toLowerCase().includes(search)
  })
  const guide = guides[kind]
  const canCreate = kind !== 'plugin'
  const label = resourceKindLabels[kind].toLowerCase()

  return (
    <div className="stack gap-5">
      <section className="panel panel-body" data-testid={`guide-${kind}`}>
        <p>{guide.body}</p>
        {guide.next ? (
          <button type="button" className="btn" onClick={() => onOpenView(guide.next!.view)}>
            {guide.next.label} <ChevronRight size={15} aria-hidden="true" />
          </button>
        ) : null}
      </section>
      {kind === 'plugin' ? (
        <BuiltinPluginsSection plugins={builtinPlugins} refreshing={refreshing} onRefresh={onRefresh} />
      ) : null}
      <section className="panel min-w-0 overflow-hidden" aria-labelledby="inventory-title" aria-busy={refreshing}>
        <div className="p-4 sm:p-5">
          <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
            <h2 id="inventory-title">{kind === 'plugin' ? 'Registered external plugin versions' : resourceKindLabels[kind]}</h2>
            <div className="flex flex-wrap gap-2">
              <button type="button" className="btn" disabled={refreshing} onClick={onRefresh}>
                <RefreshCw size={15} className={refreshing ? 'motion-safe:animate-spin' : undefined} aria-hidden="true" />
                {refreshing ? 'Refreshing…' : 'Refresh'}
              </button>
              {canCreate ? (
                <button type="button" className="btn btn-primary" onClick={onCreate} data-testid="new-resource">
                  <Plus size={16} aria-hidden="true" /> New {label}
                </button>
              ) : null}
            </div>
          </div>
          <div className="relative">
            <Search size={16} className="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-slate-500" aria-hidden="true" />
            <input
              type="search"
              aria-label={`Search ${label}s`}
              placeholder="Search namespace or name"
              className="pl-9"
              value={query}
              onChange={(event) => onQuery(event.target.value)}
            />
          </div>
          <p className="muted mt-2 text-xs tabular-nums" aria-live="polite">
            {visible.length} of {byKind.length} {label}{byKind.length === 1 ? '' : 's'} shown
          </p>
        </div>
        {visible.length ? (
          <ResourceList
            resources={visible}
            selectedKey={selectedKey}
            hideKind
            onSelect={onSelect}
            onDeleteRequest={onDeleteRequest}
          />
        ) : (
          <div className="empty-state border-t border-slate-200">
            <Route size={22} className="text-slate-500" aria-hidden="true" />
            <p className="font-semibold">{byKind.length ? 'No matching resources' : `No ${label}s yet`}</p>
            <p className="muted max-w-sm text-sm">
              {byKind.length
                ? 'Try another name.'
                : kind === 'route'
                  ? 'A model route is the routing policy. Create an entry and a pool first, or use Add routing policy on Overview.'
                  : canCreate
                    ? `Create a ${label}, then publish before it affects callers.`
                    : 'Plugin versions appear when registered with Admin.'}
            </p>
            {query ? (
              <button type="button" className="btn mt-2" onClick={() => onQuery('')}>Clear search</button>
            ) : canCreate ? (
              <button type="button" className="btn btn-primary mt-2" onClick={onCreate}>
                <Plus size={16} aria-hidden="true" /> New {label}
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
  const dialog = useRef<HTMLDialogElement>(null)

  useEffect(() => {
    const element = dialog.current
    if (!element) return
    const trigger = document.activeElement
    element.showModal()
    return () => {
      element.close()
      if (trigger instanceof HTMLElement && trigger.isConnected) trigger.focus()
    }
  }, [])

  const subtitle = resource
    ? `${resource.meta.namespace}/${resource.displayName ?? resource.meta.name} · Changes stay drafts until you publish.`
    : 'Changes stay drafts until you publish.'

  return (
    <dialog
      ref={dialog}
      id="resource-inspector"
      className="modal modal-wide"
      aria-labelledby="inspector-title"
      aria-busy={loading}
      data-testid="edit-resource-dialog"
      onCancel={(event) => { event.preventDefault(); onClose() }}
      onClick={(event) => { if (event.target === event.currentTarget) onClose() }}
    >
      <div className="stack gap-4">
        <div className="flex items-start justify-between gap-3 border-b border-slate-200 pb-4">
          <div className="min-w-0">
            <h2 id="inspector-title">Edit {resourceKindLabels[kind].toLowerCase()}</h2>
            <p className="muted mt-1 text-xs wrap-anywhere">{subtitle}</p>
          </div>
          <button
            type="button"
            className="icon-btn shrink-0 hover:bg-slate-100 hover:text-slate-900"
            aria-label="Close editor"
            title="Close"
            onClick={onClose}
            data-testid="close-editor"
          >
            <X size={18} aria-hidden="true" />
          </button>
        </div>
        {loading ? (
          <div className="empty-state" role="status">
            <LoaderCircle size={21} className="text-accent motion-safe:animate-spin" aria-hidden="true" />
            <p className="muted">Loading resource…</p>
          </div>
        ) : error ? (
          <p className="error" role="alert">{error}</p>
        ) : (
          <div className="min-w-0" key={selectedKey}>{children}</div>
        )}
      </div>
    </dialog>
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
