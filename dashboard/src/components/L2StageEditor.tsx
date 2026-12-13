import type { BuiltinPluginInfo, PluginMount, StagePipeline } from '../api/types'
import {
  l2PresetById,
  l2PresetForPipeline,
  l2Presets,
  pipelineHasMount,
  toggleL2Mount,
  type L2StageKey,
  withCurrent,
} from '../lib/catalog'
import { l2StagePlugins, mountActive, pluginKey, schemaForPlugin, type L2StageName } from '../lib/pluginSchema'
import { isHostManagedMount } from './common/hostManaged'
import { SchemaConfigEditor } from './SchemaConfigEditor'

export interface L2StageEditorProps {
  pipeline: StagePipeline
  builtinPlugins?: BuiltinPluginInfo[]
  disabled?: boolean
  onChange: (pipeline: StagePipeline) => void
}

const stageTitles: Record<L2StageKey, string> = {
  filter: 'Filter — who stays in the candidate set',
  score: 'Score — how candidates are ranked',
  pick: 'Pick — who wins',
}

interface StageOption {
  active: string
  label: string
  plugin?: BuiltinPluginInfo
  /** Already stored mount kept editable even when the catalog no longer offers it. */
  retained?: boolean
}

/**
 * L2 mount list comes from GET /admin/v1/plugins, filtered by
 * publishable === true && category === l2 && stages.includes(stage).
 * Registered-only and host-managed plugins never appear as new mounts.
 */
export function L2StageEditor({ pipeline, builtinPlugins, disabled, onChange }: L2StageEditorProps) {
  const preset = l2PresetForPipeline(pipeline)
  const presetOptions = withCurrent(l2Presets.map((item) => item.id), [preset])

  return (
    <div className="stack gap-2.5" data-testid="l2-stage-editor">
      <label>
        Start from a preset (optional)
        <select
          value={preset}
          disabled={disabled}
          data-testid="field-pool-l2-preset"
          onChange={(event) => {
            const next = l2PresetById(event.target.value)
            if (!next) return
            onChange(JSON.parse(JSON.stringify(next.pipeline)) as StagePipeline)
          }}
        >
          {presetOptions.map((id) => {
            const item = l2PresetById(id)
            return (
              <option value={id} key={id}>
                {item?.label ?? 'Custom (your toggles below)'}
              </option>
            )
          })}
        </select>
      </label>
      <p className="hint">
        Presets only fill the checkboxes. Mounts below come from the live Admin catalog: publishable L2 plugins with a matching stage.
        Registered-only plugins stay read-only in Plugin center.
      </p>
      <div className="stack gap-2">
        {(Object.keys(stageTitles) as L2StageKey[]).map((stage) => {
          const options = stageOptions(builtinPlugins, stage, pipeline)
          return (
            <fieldset key={stage} className="choice-card">
              <legend>{stageTitles[stage]}</legend>
              <div className="stack gap-2">
                {options.length ? null : <p className="hint">No publishable {stage} plugin in the current catalog.</p>}
                {options.map((option) => {
                  const checked = pipelineHasMount(pipeline, stage, option.active)
                  return (
                    <label key={option.active} className="choice">
                      <input
                        type="checkbox"
                        checked={checked}
                        disabled={disabled || (option.retained && !checked)}
                        data-testid={`l2-${stage}-${option.active}`}
                        onChange={(event) => {
                          onChange(toggleL2Mount(
                            pipeline,
                            stage,
                            option.active,
                            event.target.checked,
                            { optionalConfig: option.active === 'prefix-cache@builtin' },
                          ))
                        }}
                      />
                      <span>
                        <span className="font-medium text-slate-900">{option.label}</span>
                        <span className="muted mt-0.5 block font-mono text-[11px]">{option.active}</span>
                        {option.retained ? <span className="muted block text-[11px]">Existing mount (not offered by the current catalog)</span> : null}
                      </span>
                    </label>
                  )
                })}
              </div>
              {options
                .filter((option) => pipelineHasMount(pipeline, stage, option.active))
                .map((option) => {
                  const mount = (pipeline[stage] ?? []).find((item) => item.active === option.active)
                  if (!mount) return null
                  const schema = schemaForPlugin(builtinPlugins, option.active)
                  // Publishable plugins always get an editor (JSON fallback when
                  // the Admin catalog has no configSchema); retained mounts keep
                  // their existing config editable as raw JSON.
                  if (!option.plugin && !schema && mount.config === undefined) return null
                  return (
                    <div key={`${stage}-${option.active}-config`} className="mt-2 rounded-lg border border-slate-200 p-3">
                      <p className="muted mb-2 text-xs"><code>{option.active}</code> configuration</p>
                      <SchemaConfigEditor
                        schema={schema}
                        mount={mount}
                        disabled={disabled}
                        onChange={(next) => onChange(replaceMount(pipeline, stage, option.active, next))}
                      />
                    </div>
                  )
                })}
            </fieldset>
          )
        })}
      </div>
    </div>
  )
}

function stageOptions(
  catalog: BuiltinPluginInfo[] | undefined,
  stage: L2StageName,
  pipeline: StagePipeline,
): StageOption[] {
  const options: StageOption[] = l2StagePlugins(catalog, stage).map((plugin) => ({
    active: mountActive(plugin),
    label: plugin.displayName ?? plugin.name,
    plugin,
  }))
  const seen = new Set(options.map((item) => item.active))
  for (const mount of pipeline[stage] ?? []) {
    if (isHostManagedMount(mount.active)) continue
    const catalogPlugin = catalog?.find((item) => pluginKey(item) === mount.active || item.key === mount.active)
    if (seen.has(mount.active)) continue
    seen.add(mount.active)
    options.push({ active: mount.active, label: catalogPlugin?.displayName ?? mount.active, retained: true })
  }
  return options
}

function replaceMount(
  pipeline: StagePipeline,
  stage: L2StageKey,
  active: string,
  next: PluginMount,
): StagePipeline {
  const mounts = (pipeline[stage] ?? []).map((mount) => (mount.active === active ? next : mount))
  return { ...pipeline, [stage]: mounts }
}
