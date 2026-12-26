import { useFormCopy } from './formCopy'
import { isRawNumber, parseConfigJson } from '../lib/configJson'
import { useLayoutEffect, useRef, useState } from 'react'
import type { PluginMount } from '../api/types'
import { hasSchemaFields } from '../lib/pluginSchema'

/**
 * JSON Schema driven plugin config editor with Form / JSON tabs.
 * The public SPI is unchanged: callers own the PluginMount and receive a new
 * mount on every edit. No configSchema (older Admin) degrades to a JSON editor.
 */
export function SchemaConfigEditor({
  schema,
  mount,
  disabled,
  onChange,
}: {
  schema?: Record<string, unknown>
  mount: PluginMount
  disabled?: boolean
  onChange: (next: PluginMount) => void
}) {
  const { copy } = useFormCopy()
  const [tab, setTab] = useState<'form' | 'json'>('form')
  const objectConfig = mount.config !== null && typeof mount.config === 'object' &&
    !Array.isArray(mount.config) && !isRawNumber(mount.config)
  const hasForm = hasSchemaFields(schema) && (mount.config === undefined || objectConfig)
  const editor = useRef<HTMLDivElement>(null)
  const activeTab = hasForm ? tab : 'json'
  const config = objectConfig
    ? mount.config as Record<string, unknown>
    : {}
  const parsed = parseSchema(schema)
  const incoming = serialize(mount.config)
  const [json, setJson] = useState(() => ({ source: incoming, text: incoming, error: '' }))
  // Derived state: reset the JSON buffer when the parent changes the config,
  // without reformatting text the user is currently typing.
  const source = incoming
  const buffer = json.source === source ? json : { source, text: source, error: '' }

  function setConfig(next: Record<string, unknown>) {
    onChange({ ...mount, config: next })
  }

  function editJson(text: string) {
    const trimmed = text.trim()
    if (!trimmed) {
      setJson({ source: serialize({}), text, error: '' })
      onChange({ ...mount, config: undefined })
      return
    }
    try {
      const value = parseConfigJson(trimmed)
      setJson({ source: serialize(value), text, error: '' })
      onChange({ ...mount, config: value })
    } catch (err) {
      setJson({ source, text, error: err instanceof Error ? err.message : copy("Invalid JSON") })
    }
  }

  return (
    <div ref={editor} className="stack gap-2" data-testid="schema-config-editor">
      <div className="flex gap-4 border-b border-slate-200" role="tablist" aria-label={copy("Plugin config view")} data-testid="schema-config-tabs">
        {hasForm ? (
          <button
            type="button"
            role="tab"
            aria-selected={activeTab === 'form'}
            className={`-mb-px border-b-2 px-1 pb-2 text-sm font-semibold ${activeTab === 'form' ? 'border-accent text-inherit' : 'border-transparent text-slate-500'}`}
            data-testid="schema-tab-form"
            disabled={Boolean(buffer.error)}
            onClick={() => setTab('form')}
          >
            {copy("Form")}
          </button>
        ) : null}
        <button
          type="button"
          role="tab"
          aria-selected={activeTab === 'json'}
          className={`-mb-px border-b-2 px-1 pb-2 text-sm font-semibold ${activeTab === 'json' ? 'border-accent text-inherit' : 'border-transparent text-slate-500'}`}
          data-testid="schema-tab-json"
          onClick={() => { if (!editor.current?.querySelector('[role=alert]')) setTab('json') }}
        >
          JSON
        </button>
      </div>

      {!hasForm ? (
        <p className="hint" data-testid="schema-fallback-hint">
          {copy("No matching form for this config. Edit the config as JSON. Syntax is checked before the draft changes.")}
        </p>
      ) : null}

      {activeTab === 'form' && parsed ? (
        <fieldset className="stack gap-3" disabled={disabled}>
          <legend className="font-medium text-inherit">{copy("Plugin config")}</legend>
          {Object.entries(parsed.properties ?? {}).map(([key, prop]) => (
            <SchemaField
              key={key}
              fieldKey={key}
              prop={prop}
              required={parsed.required?.includes(key)}
              value={config[key]}
              disabled={disabled}
              onChange={(value) => setConfig({ ...config, [key]: value })}
            />
          ))}
          {missingRequired(parsed, config).length ? (
            <p className="warn text-xs" role="status" data-testid="schema-required-hint">
              {copy("Required:")} {missingRequired(parsed, config).join(', ')}
            </p>
          ) : null}
          <label className="stack gap-1 text-sm">
            <span className="muted text-xs">{copy("Live JSON preview")}</span>
            <pre className="max-h-48 overflow-auto rounded-lg bg-slate-950 p-3 font-mono text-xs text-slate-100" data-testid="schema-json-preview">{source}</pre>
          </label>
        </fieldset>
      ) : (
        <div className="stack gap-1">
          <label className="stack gap-1 text-sm">
            <span className="font-medium">{copy("Config (JSON)")}</span>
            <textarea
              className="input font-mono text-xs"
              rows={8}
              disabled={disabled}
              value={buffer.text}
              data-testid="schema-json-editor"
              onChange={(event) => editJson(event.target.value)}
            />
          </label>
          {buffer.error ? (
            <ConfigError message={buffer.error} />
          ) : (
            <p className="hint">{copy("Valid JSON. The mount config stays in sync with this text.")}</p>
          )}
        </div>
      )}
    </div>
  )
}

// A failed edit must not submit the last valid (possibly partial) draft.
// Capture direct submit events as well as clicks in every embedding dialog.
function ConfigError({ message }: { message: string }) {
  const { copy } = useFormCopy()
  const ref = useRef<HTMLParagraphElement>(null)
  useLayoutEffect(() => {
    const form = ref.current?.closest('form')
    function block(event: Event) {
      event.preventDefault()
      event.stopPropagation()
    }
    form?.addEventListener('submit', block, true)
    return () => form?.removeEventListener('submit', block, true)
  }, [])
  return <p ref={ref} className="error text-xs" role="alert" data-testid="schema-json-error">{copy("Invalid JSON:")} {message}</p>
}

function NumberField({ value, integer, disabled, onChange }: {
  integer: boolean
  value: unknown
  disabled?: boolean
  onChange: (value: unknown) => void
}) {
  const { copy } = useFormCopy()
  const source = typeof value === 'number' || isRawNumber(value) ? serialize(value) : ''
  const [invalid, setInvalid] = useState<{ text: string; error: string }>()
  return (
    <>
      <input
        className="input tabular-nums"
        type="text"
        inputMode="decimal"
        disabled={disabled}
        value={invalid?.text ?? source}
        onChange={(event) => {
          const text = event.target.value
          try {
            const next = text === '' ? undefined : parseConfigJson(text)
            if (next !== undefined && typeof next !== 'number' && !isRawNumber(next)) throw new Error(copy("Enter a JSON number."))
            if (integer && text && !/^-?\d+$/.test(text)) throw new Error(copy("Enter an integer."))
            setInvalid(undefined)
            onChange(next)
          } catch (error) {
            setInvalid({ text, error: error instanceof Error ? error.message : copy("Invalid number") })
          }
        }}
      />
      {invalid && <ConfigError message={invalid.error} />}
    </>
  )
}

interface JsonSchema {
  type?: string
  properties?: Record<string, JsonProperty>
  required?: string[]
  items?: JsonProperty
}

interface JsonProperty extends JsonSchema {
  description?: string
  enum?: unknown[]
  default?: unknown
}

function SchemaField({
  fieldKey, prop, required, value, disabled, onChange,
}: {
  fieldKey: string
  prop: JsonProperty
  required?: boolean
  value: unknown
  disabled?: boolean
  onChange: (value: unknown) => void
}) {
  const { copy } = useFormCopy()
  const current = value ?? prop.default
  const label = `${fieldKey}${required ? ' *' : ''}`
  const description = prop.description

  if (prop.enum?.length) {
    const optionText = (item: unknown) => typeof item === 'string' ? item : serialize(item)
    return (
      <label className="stack gap-1 text-sm">
        <span className="font-medium">{label}</span>
        {description ? <span className="muted text-xs">{description}</span> : null}
        <select
          className="input"
          value={current == null ? '' : optionText(current)}
          disabled={disabled}
          onChange={(event) => onChange(prop.enum?.[event.target.selectedIndex - 1])}
        >
          <option value="">—</option>
          {prop.enum.map((item) => <option key={optionText(item)} value={optionText(item)}>{optionText(item)}</option>)}
        </select>
      </label>
    )
  }

  if (prop.type === 'boolean') {
    return (
      <label className="flex items-center gap-2 text-sm">
        <input type="checkbox" checked={Boolean(current)} disabled={disabled} onChange={(event) => onChange(event.target.checked)} />
        <span className="font-medium">{label}</span>
        {description ? <span className="muted text-xs">{description}</span> : null}
      </label>
    )
  }

  if (prop.type === 'integer' || prop.type === 'number') {
    return (
      <label className="stack gap-1 text-sm">
        <span className="font-medium">{label}</span>
        {description ? <span className="muted text-xs">{description}</span> : null}
        <NumberField integer={prop.type === 'integer'} value={current} disabled={disabled} onChange={onChange} />
      </label>
    )
  }

  if (prop.type === 'object') {
    const nested = (current && typeof current === 'object' && !Array.isArray(current))
      ? current as Record<string, unknown>
      : {}
    const properties = prop.properties ?? {}
    return (
      <fieldset className="choice-card stack gap-2" disabled={disabled}>
        <legend>{label}</legend>
        {description ? <p className="hint">{description}</p> : null}
        {Object.entries(properties).map(([key, child]) => (
          <SchemaField
            key={key}
            fieldKey={key}
            prop={child}
            required={prop.required?.includes(key)}
            value={nested[key]}
            disabled={disabled}
            onChange={(next) => onChange({ ...nested, [key]: next })}
          />
        ))}
        {!Object.keys(properties).length ? <p className="hint">{copy("Free-form object — use the JSON tab to edit its values.")}</p> : null}
      </fieldset>
    )
  }

  if (prop.type === 'array') {
    const rows = Array.isArray(current) ? current : []
    const item = prop.items ?? { type: 'string' }
    return (
      <fieldset className="choice-card stack gap-2" disabled={disabled}>
        <legend>{label}</legend>
        {description ? <p className="hint">{description}</p> : null}
        {rows.map((row, index) => (
          <div className="flex items-end gap-2" key={index}>
            <div className="min-w-0 flex-1">
              <SchemaField
                fieldKey={`${fieldKey}[${index}]`}
                prop={item}
                value={row}
                disabled={disabled}
                onChange={(next) => onChange(rows.map((old, at) => at === index ? next : old))}
              />
            </div>
            <button
              type="button"
              className="btn"
              disabled={disabled}
              onClick={() => onChange(rows.filter((_, at) => at !== index))}
            >
              {copy("Remove")}
            </button>
          </div>
        ))}
        <button
          type="button"
          className="btn"
          disabled={disabled}
          onClick={() => onChange([...rows, defaultValue(item)])}
        >
          {copy("Add item")}
        </button>
      </fieldset>
    )
  }

  return (
    <label className="stack gap-1 text-sm">
      <span className="font-medium">{label}</span>
      {description ? <span className="muted text-xs">{description}</span> : null}
      <input
        className="input"
        disabled={disabled}
        value={current == null ? '' : typeof current === 'string' ? current : serialize(current)}
        onChange={(event) => onChange(event.target.value)}
      />
    </label>
  )
}

function defaultValue(prop: JsonProperty): unknown {
  if (prop.default !== undefined) return prop.default
  if (prop.enum?.length) return prop.enum[0]
  switch (prop.type) {
    case 'boolean': return false
    case 'integer':
    case 'number': return 0
    case 'object': return {}
    case 'array': return []
    default: return ''
  }
}

function missingRequired(schema: JsonSchema, config: Record<string, unknown>): string[] {
  return (schema.required ?? []).filter((key) => config[key] === undefined || config[key] === '')
}

function parseSchema(raw?: Record<string, unknown>): JsonSchema | null {
  if (!raw || typeof raw !== 'object') return null
  return raw as JsonSchema
}

function serialize(value: unknown): string {
  if (value === undefined) return '{}'
  try {
    return JSON.stringify(value, null, 2) ?? '{}'
  } catch {
    return '{}'
  }
}
