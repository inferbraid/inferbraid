import { useFormCopy } from '../formCopy'
import type { BuiltinPluginInfo, PluginMount } from '../../api/types'
import { mountActive, pluginKey, publishablePlugins, schemaForPlugin } from '../../lib/pluginSchema'
import { isHostManagedMount } from './hostManaged'
import { SchemaConfigEditor } from '../SchemaConfigEditor'

export interface PluginMountSelectorProps {
  label: string
  catalog?: BuiltinPluginInfo[]
  category: string
  stages: readonly string[]
  mounts: PluginMount[]
  onChange: (mounts: PluginMount[]) => void
  disabled?: boolean
  description?: string
  testId?: string
}

/**
 * Catalog-driven mount checklist used by Entry observers, route L1,
 * pool metrics collectors and other stage editors. Only publishable plugins
 * whose stages include the requested stage can be added.
 */
export function PluginMountSelector({
  label, catalog, category, stages, mounts, onChange, disabled, description, testId,
}: PluginMountSelectorProps) {
  const { copy } = useFormCopy()
  const available = publishablePlugins(catalog, { category, stages })
  const options: { active: string; label: string; retained?: boolean; catalogPlugin?: BuiltinPluginInfo }[] =
    available.map((plugin) => ({ active: mountActive(plugin), label: plugin.displayName ?? plugin.name, catalogPlugin: plugin }))
  const seen = new Set(options.map((item) => item.active))
  for (const mount of mounts) {
    if (isHostManagedMount(mount.active) || seen.has(mount.active)) continue
    const retained = catalog?.find((item) => pluginKey(item) === mount.active || item.key === mount.active)
    seen.add(mount.active)
    options.push({ active: mount.active, label: retained?.displayName ?? mount.active, retained: true })
  }

  function toggle(active: string, enabled: boolean) {
    const rest = mounts.filter((mount) => mount.active !== active)
    onChange(enabled ? [...rest, { active }] : rest)
  }

  function replace(active: string, next: PluginMount) {
    onChange(mounts.map((mount) => mount.active === active ? next : mount))
  }

  return (
    <fieldset className="choice-card" data-testid={testId} disabled={disabled}>
      <legend>{label}</legend>
      {description ? <p className="hint">{description}</p> : null}
      {disabled && <p className="hint">{copy('Mount editing is disabled. Check your edit permissions and the resource status.')}</p>}
      {!options.length ? (
        <p className="hint">{copy('No publishable {0} plugin for stages {1} in the current Admin catalog.', category, stages.join(' / '))}</p>
      ) : null}
      {mounts.length > 1 && <ol>{mounts.map((mount, index) => {
        const movable = (i: number) => options.some(option => !option.retained && option.active === mounts[i]?.active &&
          schemaForPlugin(catalog, option.active))
        if (!movable(index)) return null
        return <li key={index}>{index + 1}. {mount.active}
          {[-1, 1].map(offset => movable(index + offset) && <button type="button" className="btn" key={offset}
            onClick={() => {
              const ordered = mounts.slice()
              ordered.splice(index, 1)
              ordered.splice(index + offset, 0, mount)
              onChange(ordered)
            }}>{offset < 0 ? copy('Move up') : copy('Move down')}</button>)}
        </li>
      })}</ol>}
      <div className="stack gap-2">
        {options.map((option) => {
          const mount = mounts.find((item) => item.active === option.active)
          const schema = schemaForPlugin(catalog, option.active)
          const required = Boolean(mount) && stages.includes('RequestAdmit')
          const reason = option.retained ? copy('Existing mount (not offered by the current catalog)')
            : !schema && option.catalogPlugin?.schemaStatus !== 'approved' ? copy('No approved configuration schema. Mount changes are disabled.')
            : !schema ? copy('The schema or sensitive data policy does not meet editor requirements.')
            : required ? copy('An existing RequestAdmit mount cannot be removed here.')
            : undefined
          return (
            <div key={option.active} className="stack gap-2">
              <label className="choice">
                <input
                  type="checkbox"
                  checked={Boolean(mount)}
                  disabled={disabled || option.retained || !schema || required}
                  data-testid={`mount-${option.active}`}
                  onChange={(event) => toggle(option.active, event.target.checked)}
                />
                <span>
                  <span className="font-medium wrap-anywhere">{option.label}</span>
                  <span className="muted mt-0.5 block font-mono text-[11px]">{option.active}</span>
                  {reason && <span className="hint block">{reason}</span>}
                </span>
              </label>
              {mount && !option.retained && schema ? (
                <div className="rounded-lg border border-slate-200 p-3" data-testid={`mount-config-${option.active}`}>
                  <SchemaConfigEditor
                    schema={schema}
                    mount={mount}
                    disabled={disabled}
                    onChange={(next) => replace(option.active, next)}
                  />
                </div>
              ) : null}
            </div>
          )
        })}
      </div>
    </fieldset>
  )
}
