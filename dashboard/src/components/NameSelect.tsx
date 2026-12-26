import { useFormCopy } from './formCopy'
interface NameSelectProps {
  label: string
  name?: string
  values: string[]
  value?: string
  defaultValue?: string
  required?: boolean
  allowEmpty?: boolean
  emptyLabel?: string
  placeholder?: string
  disabled?: boolean
  hint?: string
  testId?: string
  onChange?: (value: string) => void
}

export function NameSelect({
  label, name, values, value, defaultValue, required, allowEmpty, emptyLabel, placeholder, disabled, hint, testId, onChange,
}: NameSelectProps) {
  const { copy } = useFormCopy()
  const blocked = Boolean(required && values.length === 0)
  const blank = blocked
    ? (emptyLabel ?? copy("Nothing to select yet"))
    : (allowEmpty ? (emptyLabel ?? copy("None")) : (placeholder ?? copy("Select…")))
  return (
    <label>
      {label}
      <select
        name={name}
        required={Boolean(required) && !blocked}
        disabled={disabled || blocked}
        value={value}
        defaultValue={value === undefined ? defaultValue ?? '' : undefined}
        data-testid={testId}
        onChange={onChange ? (event) => onChange(event.target.value) : undefined}
      >
        <option value="">{blank}</option>
        {values.map((item) => <option key={item} value={item}>{item}</option>)}
      </select>
      {hint ? <span className="muted text-xs">{hint}</span> : null}
    </label>
  )
}
