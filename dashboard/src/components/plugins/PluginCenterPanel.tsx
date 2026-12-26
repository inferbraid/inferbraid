import { useMemo, useState } from 'react'
import type { BuiltinPluginInfo, PluginMount } from '../../api/types'
import type { WorkspaceView } from '../SideNav'
import {
  categoryMatches,
  isExternalPlugin,
  pluginCategories,
  pluginKey,
  pluginStages,
  pluginState,
  type PluginCategoryId,
  type PluginSource,
} from '../../lib/pluginSchema'
import { Drawer } from '../Drawer'
import { approvedSchema } from '../../lib/pluginSchema'
import { SchemaConfigEditor } from '../SchemaConfigEditor'

const sourceFilters: { id: PluginSource; label: string }[] = [
  { id: 'all', label: 'All sources' },
  { id: 'builtin', label: 'Builtin' },
  { id: 'external', label: 'External gRPC' },
]

export interface PluginCenterPanelProps {
  plugins: BuiltinPluginInfo[]
  registeredCount: number
  onOpenView: (view: WorkspaceView) => void
  /** Override the mount destination for a plugin (defaults by category). */
  onMountView?: (plugin: BuiltinPluginInfo) => WorkspaceView
}

/** Card-style plugin center with source/category filters and a shared schema drawer. */
export function PluginCenterPanel({ plugins, registeredCount, onOpenView, onMountView }: PluginCenterPanelProps) {
  const [category, setCategory] = useState<PluginCategoryId>('all')
  const [source, setSource] = useState<PluginSource>('all')
  const [selected, setSelected] = useState<BuiltinPluginInfo | null>(null)

  const filtered = useMemo(() => plugins.filter((plugin) => {
    if (category !== 'all' && !categoryMatches(plugin, category)) return false
    if (source === 'builtin' && isExternalPlugin(plugin)) return false
    if (source === 'external' && !isExternalPlugin(plugin)) return false
    return true
  }), [plugins, category, source])

  return (
    <div className="stack gap-4" data-testid="plugin-center">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <p className="muted max-w-2xl text-sm">
          Live catalog from <code>GET /admin/v1/plugins</code>. Only publishable plugins can be mounted in entry, route, and pool editors.
          Host-managed telemetry is owned by the gateway process and never enters a publish list.
        </p>
        <button
          type="button"
          className="btn btn-primary"
          data-testid="register-plugin-version"
          onClick={() => onOpenView('plugin')}
        >
          Register external plugin version{registeredCount ? ` (${registeredCount})` : ''}
        </button>
      </div>

      <div className="flex flex-wrap items-center gap-2">
        <div className="flex flex-wrap gap-1 border-b border-slate-200" role="tablist" aria-label="Plugin category">
          {pluginCategories.map((item) => (
            <button
              key={item.id}
              type="button"
              role="tab"
              aria-selected={category === item.id}
              data-testid={`plugin-category-${item.id}`}
              className={`-mb-px border-b-2 px-2 pb-2 text-sm font-semibold ${category === item.id ? 'border-accent text-slate-950' : 'border-transparent text-slate-500'}`}
              onClick={() => setCategory(item.id)}
            >
              {item.label}
            </button>
          ))}
        </div>
        <select
          aria-label="Filter plugins by source"
          className="w-auto min-w-[150px] py-1.5 text-xs"
          data-testid="plugin-source-filter"
          value={source}
          onChange={(event) => setSource(event.target.value as PluginSource)}
        >
          {sourceFilters.map((item) => <option key={item.id} value={item.id}>{item.label}</option>)}
        </select>
      </div>

      <p className="muted text-xs tabular-nums" aria-live="polite" data-testid="plugin-count">
        {filtered.length} of {plugins.length} plugins shown
      </p>

      {filtered.length ? (
        <ul className="grid gap-3 md:grid-cols-2" data-testid="plugin-cards">
          {filtered.map((plugin) => {
            const state = pluginState(plugin)
            return (
              <li key={pluginKey(plugin)} className="panel panel-body" data-testid={`plugin-card-${pluginKey(plugin)}`}>
                <div className="flex flex-wrap items-start justify-between gap-2">
                  <div className="min-w-0">
                    <p className="font-semibold text-slate-950">{plugin.displayName ?? plugin.name}</p>
                    <p className="muted font-mono text-xs">{pluginKey(plugin)} <span className="font-sans">· {plugin.category}</span></p>
                  </div>
                  <span className={`badge ${state === 'Publishable' ? 'badge-ready' : 'badge-pending'}`} data-testid={`plugin-state-${pluginKey(plugin)}`}>
                    {state}
                  </span>
                </div>
                <p className="muted mt-2 text-xs">
                  Runtime <code>{plugin.runtime}</code> · state <code>{plugin.state ?? 'registered'}</code> · Stages: {pluginStages(plugin).join(', ') || '—'}
                </p>
                {plugin.description ? <p className="mt-2 text-sm text-slate-700">{plugin.description}</p> : null}
                {plugin.note ? <p className="muted mt-2 text-xs">{plugin.note}</p> : null}
                {state !== 'Publishable' ? (
                  <p className="warn mt-2 text-xs" data-testid={`plugin-readonly-${pluginKey(plugin)}`}>
                    {state === 'Host-Managed'
                      ? 'Host-managed instance; enable it on the gateway host instead of mounting it on an Entry.'
                      : 'Registered, but the formal request path is not wired up yet — this plugin cannot be mounted.'}
                  </p>
                ) : null}
                <div className="mt-3 flex flex-wrap gap-2">
                  <button
                    type="button"
                    className="btn"
                    data-testid={`plugin-schema-${pluginKey(plugin)}`}
                    onClick={() => setSelected(plugin)}
                  >
                    ConfigSchema & details
                  </button>
                  {state === 'Publishable' ? (
                    <button
                      type="button"
                      className="btn btn-secondary"
                      data-testid={`plugin-goto-mount-${pluginKey(plugin)}`}
                      onClick={() => onOpenView(onMountView ? onMountView(plugin) : mountView(plugin))}
                    >
                      Go to mount page
                    </button>
                  ) : null}
                </div>
              </li>
            )
          })}
        </ul>
      ) : (
        <div className="empty-state panel"><p className="muted">No plugins match the current filters.</p></div>
      )}

      <PluginSchemaDrawer
        plugin={selected}
        onClose={() => setSelected(null)}
        onOpenView={onOpenView}
        onMountView={onMountView}
      />
    </div>
  )
}

/** Uses the same SchemaConfigEditor as the actual mount forms. */
export function PluginSchemaDrawer({ plugin, onClose, onOpenView, onMountView }: {
  plugin: BuiltinPluginInfo | null
  onClose: () => void
  onOpenView?: (view: WorkspaceView) => void
  onMountView?: (plugin: BuiltinPluginInfo) => WorkspaceView
}) {
  const [mount, setMount] = useState<PluginMount>({ active: '' })
  const [shown, setShown] = useState<string>('')
  const key = plugin ? pluginKey(plugin) : ''
  if (key && key !== shown) {
    setShown(key)
    setMount({ active: key })
  }
  return (
    <Drawer
      open={Boolean(plugin)}
      title={plugin ? (plugin.displayName ?? plugin.key) : ''}
      subtitle={plugin ? `${pluginKey(plugin)} · ${pluginState(plugin)} · runtime ${plugin.runtime}` : undefined}
      onClose={onClose}
      testId="plugin-schema-drawer"
    >
      {plugin ? (
        <div className="stack gap-4">
          <div className="stack gap-1">
            <p className="muted text-xs">Stages</p>
            <p className="font-mono text-xs">{pluginStages(plugin).join(', ') || '—'}</p>
          </div>
          {plugin.description ? <p className="text-sm text-slate-700">{plugin.description}</p> : null}
          {plugin.note ? <p className="muted text-xs">{plugin.note}</p> : null}
          <div className="stack gap-1">
            <p className="font-medium text-sm">ConfigSchema preview</p>
            <p className="hint">The same Form / JSON editor used by entry, route and pool mount forms.</p>
            {approvedSchema(plugin) ? <SchemaConfigEditor
              schema={plugin.configSchema}
              mount={mount}
              onChange={setMount}
            /> : <p>Read-only · schema {plugin.schemaStatus ?? 'unknown'} · sensitive policy {plugin.sensitivePolicy ?? 'unknown'}</p>}
          </div>
          <div className="stack gap-1">
            <p className="font-medium text-sm">Raw schema</p>
            <pre className="max-h-64 overflow-auto rounded-lg bg-slate-950 p-3 font-mono text-xs text-slate-100" data-testid="plugin-schema-json">
              {approvedSchema(plugin) ? JSON.stringify(plugin.configSchema, null, 2) : 'Schema unavailable for preview'}
            </pre>
          </div>
          {onOpenView && pluginState(plugin) === 'Publishable' ? (
            <button
              type="button"
              className="btn btn-primary"
              data-testid="plugin-drawer-goto-mount"
              onClick={() => { onClose(); onOpenView(onMountView ? onMountView(plugin) : mountView(plugin)) }}
            >
              Go to mount page
            </button>
          ) : null}
        </div>
      ) : null}
    </Drawer>
  )
}

function mountView(plugin: BuiltinPluginInfo): WorkspaceView {
  switch ((plugin.category ?? '').toLowerCase()) {
    case 'l1': return 'route'
    case 'l2':
    case 'metrics_collector': return 'pool'
    case 'upstream_executor': return 'plugin'
    default: return 'entry'
  }
}
