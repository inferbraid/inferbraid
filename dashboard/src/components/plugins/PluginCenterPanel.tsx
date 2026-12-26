import { mountView } from './pluginMountView'
import { usePluginCopy } from './pluginCopy'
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

export interface PluginCenterPanelProps {
  plugins: BuiltinPluginInfo[]
  registeredCount: number
  canRead?: boolean
  canMount?: (plugin: BuiltinPluginInfo) => boolean
  onSelect?: (plugin?: BuiltinPluginInfo) => void
  onOpenView: (view: WorkspaceView) => void
  /** Override the mount destination for a plugin (defaults by category). */
  onMountView?: (plugin: BuiltinPluginInfo) => WorkspaceView
}

/** Card-style plugin center with source/category filters and a shared schema drawer. */
export function PluginCenterPanel({ plugins, registeredCount, canRead = true, canMount, onSelect, onOpenView, onMountView }: PluginCenterPanelProps) {
  const t = usePluginCopy()
  const [category, setCategory] = useState<PluginCategoryId>('all')
  const [source, setSource] = useState<PluginSource>('all')
  const [query, setQuery] = useState('')
  const [status, setStatus] = useState('')
  const [selected, setSelected] = useState<BuiltinPluginInfo | null>(null)

  const filtered = useMemo(() => plugins.filter((plugin) => {
    if (category !== 'all' && !categoryMatches(plugin, category)) return false
    if (source === 'builtin' && isExternalPlugin(plugin)) return false
    if (source === 'external' && !isExternalPlugin(plugin)) return false
    if (status && pluginState(plugin) !== status) return false
    const term = query.trim().toLowerCase()
    return !term || [pluginKey(plugin), plugin.displayName, plugin.category, ...pluginStages(plugin), plugin.note]
      .some(value => value?.toLowerCase().includes(term))
  }), [plugins, category, source, status, query])

  return (
    <div className="stack gap-4" data-testid="plugin-center">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <p className="muted max-w-2xl text-sm">
          {t.catalog}
        </p>
        {canRead ? <button type="button" className="btn btn-primary" data-testid="register-plugin-version"
          onClick={() => onSelect ? onSelect() : onOpenView('plugin')}>
          {t.manage} ({registeredCount})
        </button> : <p>{t.denied}</p>}
      </div>

      <div className="flex flex-wrap items-center gap-2">
        <div className="flex flex-wrap gap-1 border-b border-slate-200" role="group" aria-label={t.categories}>
          {pluginCategories.map((item, i) => (
            <button
              key={item.id}
              type="button"
              aria-pressed={category === item.id}
              data-testid={`plugin-category-${item.id}`}
              className={`-mb-px border-b-2 px-2 pb-2 text-sm font-semibold ${category === item.id ? 'border-accent' : 'border-transparent muted'}`}
              onClick={() => setCategory(item.id)}
            >
              {t.tabs[i]}
            </button>
          ))}
        </div>
      </div>
      <div className="grid gap-2 sm:grid-cols-[1fr_10rem_11rem]">
        <input type="search" value={query} onChange={event => setQuery(event.target.value)}
          aria-label={t.search} placeholder={t.search} />
        <select aria-label={t.statusFilter} value={status} onChange={event => setStatus(event.target.value)}>
          <option value="">{t.allStates}</option>
          {(['Publishable', 'Registered', 'Host-Managed'] as const).map(state =>
            <option key={state} value={state}>{t[state]}</option>)}
        </select>
        <select
          aria-label={t.filter}
          className="min-w-0"
          data-testid="plugin-source-filter"
          value={source}
          onChange={(event) => setSource(event.target.value as PluginSource)}
        >
          {['all', 'builtin', 'external'].map((id, i) => <option key={id} value={id}>{t.sources[i]}</option>)}
        </select>
      </div>

      <p className="muted text-xs tabular-nums" aria-live="polite" data-testid="plugin-count">
        {filtered.length} / {plugins.length} {t.shown}
      </p>

      {filtered.length ? (
        <ul className="grid gap-3 md:grid-cols-2" data-testid="plugin-cards">
          {filtered.map((plugin) => {
            const state = pluginState(plugin)
            return (
              <li key={pluginKey(plugin)} className="panel panel-body min-w-0 [overflow-wrap:anywhere]" data-testid={`plugin-card-${pluginKey(plugin)}`}>
                <div className="flex flex-wrap items-start justify-between gap-2">
                  <div className="min-w-0">
                    <p className="font-semibold">{plugin.displayName ?? plugin.name}</p>
                    <p className="muted font-mono text-xs">{pluginKey(plugin)} <span className="font-sans">· {plugin.category}</span></p>
                  </div>
                  <span className={`badge ${state === 'Publishable' ? 'badge-ready' : 'badge-pending'}`} data-testid={`plugin-state-${pluginKey(plugin)}`}>
                    {t[state]}
                  </span>
                </div>
                <p className="muted mt-2 text-xs">
                  {t.runtime} <code>{plugin.runtime}</code> · {t.state} <code>{plugin.state ?? t.unknown}</code> · {t.stages} · {pluginStages(plugin).join(', ') || '—'}
                </p>
                {plugin.description ? <p className="mt-2 text-sm">{plugin.description}</p> : null}
                {plugin.note && <details className="muted mt-2 text-xs">
                  <summary className="cursor-pointer">{t.catalogNote}</summary>
                  <p className="mt-1">{plugin.note}</p>
                </details>}
                {state !== 'Publishable' ? (
                  <p className="warn mt-2 text-xs" data-testid={`plugin-readonly-${pluginKey(plugin)}`}>
                    {state === 'Host-Managed'
                      ? t.host : t.blocked}
                  </p>
                ) : null}
                {!approvedSchema(plugin) && <p className="muted mt-2 text-xs">{t.locked} Schema {plugin.schemaStatus ?? t.unknown} · {t.policy} {plugin.sensitivePolicy ?? t.unknown}</p>}
                <div className="mt-3 flex flex-wrap gap-2">
                  {isExternalPlugin(plugin) && state === 'Publishable' && canRead && onSelect &&
                    <button className="btn btn-primary" onClick={() => onSelect(plugin)}>{t.select}</button>}
                  <button
                    type="button"
                    className="btn"
                    data-testid={`plugin-schema-${pluginKey(plugin)}`}
                    onClick={() => setSelected(plugin)}
                  >
                    {t.details}
                  </button>
                  {state === 'Publishable' && (!canMount || canMount(plugin)) ? (
                    <button
                      type="button"
                      className="btn btn-secondary"
                      data-testid={`plugin-goto-mount-${pluginKey(plugin)}`}
                      onClick={() => onOpenView(onMountView ? onMountView(plugin) : mountView(plugin))}
                    >
                      {t.mount}
                    </button>
                  ) : null}
                </div>
              </li>
            )
          })}
        </ul>
      ) : (
        <div className="empty-state panel"><p className="muted">{t.empty}</p></div>
      )}

      <PluginSchemaDrawer
        plugin={selected}
        onClose={() => setSelected(null)}
        onOpenView={selected && canMount && !canMount(selected) ? undefined : onOpenView}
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
  const t = usePluginCopy()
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
      subtitle={plugin ? `${pluginKey(plugin)} · ${t[pluginState(plugin)]} · ${t.runtime} ${plugin.runtime}` : undefined}
      onClose={onClose}
      testId="plugin-schema-drawer"
    >
      {plugin ? (
        <div className="stack gap-4">
          <div className="stack gap-1">
            <p className="muted text-xs">{t.stages}</p>
            <p className="font-mono text-xs">{pluginStages(plugin).join(', ') || '—'}</p>
          </div>
          {plugin.description ? <p className="text-sm">{plugin.description}</p> : null}
          {plugin.note ? <p className="muted text-xs">{plugin.note}</p> : null}
          <div className="stack gap-1">
            <p className="font-medium text-sm">{t.previewSchema}</p>
            <p className="hint">{t.sandbox}</p>
            {approvedSchema(plugin) ? <SchemaConfigEditor
              schema={plugin.configSchema}
              mount={mount}
              onChange={setMount}
            /> : <p>{t.locked} Schema {plugin.schemaStatus ?? t.unknown} · {t.policy} {plugin.sensitivePolicy ?? t.unknown}</p>}
          </div>
          <div className="stack gap-1">
            <p className="font-medium text-sm">{t.raw}</p>
            <pre className="max-h-64 overflow-auto rounded-lg bg-slate-950 p-3 font-mono text-xs text-slate-100" data-testid="plugin-schema-json">
              {approvedSchema(plugin) ? JSON.stringify(plugin.configSchema, null, 2) : t.unavailable}
            </pre>
          </div>
          {onOpenView && pluginState(plugin) === 'Publishable' ? (
            <button
              type="button"
              className="btn btn-primary"
              data-testid="plugin-drawer-goto-mount"
              onClick={() => { onClose(); onOpenView(onMountView ? onMountView(plugin) : mountView(plugin)) }}
            >
              {t.mount}
            </button>
          ) : null}
        </div>
      ) : null}
    </Drawer>
  )
}
