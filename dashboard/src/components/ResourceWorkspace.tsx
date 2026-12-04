import { useRef, useState, type ReactNode } from 'react'
import { Boxes, GitBranch, Layers3, LoaderCircle, Plus, RefreshCw, Search, SquareMousePointer } from 'lucide-react'
import type { ListedResource, ResourceKind, Status } from '../api/types'
import type { NewResource } from '../lib/createResource'
import { getReleaseGroups } from '../lib/release'
import { resourceKindLabels } from '../lib/resourceKey'
import { CreateResourceDialog } from './CreateResourceDialog'
import { ResourceList } from './ResourceList'

interface ResourceWorkspaceProps {
  resources: ListedResource[]
  status: Status
  selectedKey?: string
  refreshing: boolean
  onRefresh: () => void
  onCreate: (resource: NewResource) => Promise<void>
  onSelect: (resource: ListedResource) => void
  onDeleteRequest: (resource: ListedResource) => void
  loading: boolean
  error?: string
  children?: ReactNode
}

export function ResourceWorkspace({
  resources, status, selectedKey, refreshing, onRefresh, onCreate, onSelect, onDeleteRequest, loading, error, children,
}: ResourceWorkspaceProps) {
  const [query, setQuery] = useState('')
  const [kind, setKind] = useState('')
  const [creating, setCreating] = useState(false)
  const inspector = useRef<HTMLElement>(null)
  const search = query.trim().toLowerCase()
  const visible = resources.filter((resource) => {
    const name = `${resource.meta.namespace}/${resource.displayName ?? resource.meta.name}`
    return (!kind || resource.kind === kind) && name.toLowerCase().includes(search)
  })
  const groups = getReleaseGroups(status)
  const namespaces = new Set(resources.map((resource) => resource.meta.namespace))
  const metrics = [
    { label: 'Declarations', value: resources.length, note: 'Visible in this session', icon: Layers3 },
    { label: 'Namespaces', value: namespaces.size, note: 'With visible declarations', icon: Boxes },
    { label: 'Release groups', value: groups.length, note: groups.length ? `${groups.filter((g) => g.converged).length} converged` : 'None reported by Admin', icon: GitBranch },
  ]

  function inspect(resource: ListedResource) {
    onSelect(resource)
    if (window.matchMedia?.('(width < 64rem)').matches) {
      inspector.current?.focus({ preventScroll: true })
      inspector.current?.scrollIntoView?.({ block: 'start' })
    }
  }

  return (
    <>
      <dl className="grid gap-3 sm:grid-cols-3">
        {metrics.map(({ label, value, note, icon: Icon }) => (
          <div className="panel flex items-start gap-3 p-4 sm:p-5" key={label}>
            <span className="icon-tile"><Icon size={18} aria-hidden="true" /></span>
            <div className="min-w-0">
              <dt className="text-sm font-medium text-slate-600">{label}</dt>
              <dd className="mt-1 text-2xl font-semibold leading-none tabular-nums text-slate-950">{value}</dd>
              <dd className="muted mt-2 text-xs">{note}</dd>
            </div>
          </div>
        ))}
      </dl>
      <div className="grid items-start gap-5 lg:grid-cols-[minmax(0,1.55fr)_minmax(315px,1fr)]">
        <section className="panel min-w-0 overflow-hidden" aria-labelledby="inventory-title" aria-busy={refreshing}>
          <div className="p-4 sm:p-5">
            <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
              <h2 id="inventory-title">Configuration inventory</h2>
              <div className="flex flex-wrap gap-2">
                <button type="button" className="btn" disabled={refreshing} onClick={onRefresh}>
                  <RefreshCw size={15} className={refreshing ? 'motion-safe:animate-spin' : undefined} aria-hidden="true" />
                  {refreshing ? 'Refreshing…' : 'Refresh'}
                </button>
                <button type="button" className="btn btn-primary" onClick={() => setCreating(true)}>
                  <Plus size={16} aria-hidden="true" /> New resource
                </button>
              </div>
            </div>
            <div className="grid gap-2 sm:grid-cols-[minmax(0,1fr)_auto]">
              <div className="relative">
                <Search size={16} className="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-slate-500" aria-hidden="true" />
                <input
                  type="search"
                  aria-label="Search resources"
                  placeholder="Search namespace or name"
                  className="pl-9"
                  value={query}
                  onChange={(e) => setQuery(e.target.value)}
                />
              </div>
              <select aria-label="Resource type" value={kind} onChange={(e) => setKind(e.target.value)}>
                <option value="">All resource types</option>
                {(Object.keys(resourceKindLabels) as ResourceKind[]).map((value) => (
                  <option value={value} key={value}>{resourceKindLabels[value]}</option>
                ))}
              </select>
            </div>
            <p className="muted mt-2 text-xs tabular-nums" aria-live="polite">{visible.length} of {resources.length} shown</p>
          </div>
          {visible.length ? (
            <ResourceList resources={visible} selectedKey={selectedKey} onSelect={inspect} onDeleteRequest={onDeleteRequest} />
          ) : (
            <div className="empty-state border-t border-slate-200">
              <Search size={22} className="text-slate-500" aria-hidden="true" />
              <p className="font-semibold">{resources.length ? 'No matching resources' : 'No resources available'}</p>
              <p className="muted text-sm">{resources.length ? 'Try another name or resource type.' : 'Create a resource to start configuring this gateway.'}</p>
              {query || kind ? (
                <button type="button" className="btn mt-2" onClick={() => { setQuery(''); setKind('') }}>Clear filters</button>
              ) : null}
            </div>
          )}
        </section>
        <section
          ref={inspector}
          id="resource-inspector"
          className="panel min-w-0 scroll-mt-4 overflow-hidden"
          tabIndex={-1}
          aria-labelledby="inspector-title"
          aria-busy={loading}
        >
          <div className="border-b border-slate-200 px-4 py-4 sm:px-5">
            <h2 id="inspector-title">Resource details</h2>
          </div>
          {loading ? (
            <div className="empty-state" role="status">
              <LoaderCircle size={21} className="text-accent motion-safe:animate-spin" aria-hidden="true" />
              <p className="muted">Loading resource…</p>
            </div>
          ) : error ? (
            <p className="error m-4" role="alert">{error}</p>
          ) : selectedKey ? (
            <div className="min-w-0 p-4 sm:p-5" key={selectedKey}>{children}</div>
          ) : (
            <div className="empty-state">
              <span className="icon-tile"><SquareMousePointer size={20} aria-hidden="true" /></span>
              <p className="font-semibold">Select a resource</p>
              <p className="muted max-w-xs text-sm">Open an entry, backend pool, or credential to see its configuration and available actions.</p>
            </div>
          )}
        </section>
      </div>
      {creating ? (
        <CreateResourceDialog
          resources={resources}
          groups={groups.map((group) => group.releaseGroup)}
          onClose={() => setCreating(false)}
          onCreate={async (resource) => {
            await onCreate(resource)
            setKind('')
            setQuery('')
            setCreating(false)
          }}
        />
      ) : null}
    </>
  )
}
