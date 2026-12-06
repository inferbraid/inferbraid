import type { StagePipeline } from '../api/types'
import {
  l2PresetById,
  l2PresetForPipeline,
  l2Presets,
  l2StageCatalog,
  pipelineHasMount,
  toggleL2Mount,
  type L2StageKey,
  withCurrent,
} from '../lib/catalog'

export interface L2StageEditorProps {
  pipeline: StagePipeline
  disabled?: boolean
  onChange: (pipeline: StagePipeline) => void
}

const stageTitles: Record<L2StageKey, string> = {
  filter: 'Filter — who stays in the candidate set',
  score: 'Score — how candidates are ranked',
  pick: 'Pick — who wins',
}

export function L2StageEditor({ pipeline, disabled, onChange }: L2StageEditorProps) {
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
        Presets only fill the checkboxes. Turn plugins on or off below to build the real L2 pipeline.
      </p>
      <div className="stack gap-2">
        {(Object.keys(l2StageCatalog) as L2StageKey[]).map((stage) => (
          <fieldset key={stage} className="choice-card">
            <legend>{stageTitles[stage]}</legend>
            <div className="stack gap-2">
              {l2StageCatalog[stage].map((plugin) => {
                const checked = pipelineHasMount(pipeline, stage, plugin.active)
                const short = plugin.label.includes('—')
                  ? plugin.label.slice(plugin.label.indexOf('—') + 1).trim()
                  : plugin.label
                return (
                  <label key={plugin.active} className="choice">
                    <input
                      type="checkbox"
                      checked={checked}
                      disabled={disabled}
                      data-testid={`l2-${stage}-${plugin.active}`}
                      onChange={(event) => {
                        onChange(toggleL2Mount(
                          pipeline,
                          stage,
                          plugin.active,
                          event.target.checked,
                          { optionalConfig: 'optionalConfig' in plugin && plugin.optionalConfig },
                        ))
                      }}
                    />
                    <span>
                      <span className="font-medium text-slate-900">{short}</span>
                      <span className="muted mt-0.5 block font-mono text-[11px]">{plugin.active}</span>
                    </span>
                  </label>
                )
              })}
            </div>
          </fieldset>
        ))}
      </div>
    </div>
  )
}
