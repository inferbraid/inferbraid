import { useFormCopy } from './formCopy'
import { useState, type FormEvent } from 'react'
import type { Credential, CredentialWrite } from '../api/types'
import { isRedactedMetadataValue, redactSecretEcho } from '../lib/secrets'
import { isCrdSource } from '../lib/sources'
import { validateCredentialWrite, type FieldError } from '../lib/validation'

export interface CredentialFormProps {
  existing?: Credential | null
  onSubmit: (write: CredentialWrite) => Promise<void>
  disabled?: boolean
}

export function CredentialForm({ existing, onSubmit, disabled }: CredentialFormProps) {
  const { copy } = useFormCopy()
  const [material, setMaterial] = useState('')
  const [errors, setErrors] = useState<FieldError[]>([])
  const [submitted, setSubmitted] = useState(false)
  const [busy, setBusy] = useState(false)
  const [formError, setFormError] = useState<string | null>(null)
  const readOnlySource = isCrdSource(existing?.meta.source)
  const locked = disabled || busy || readOnlySource

  async function handleSubmit(e: FormEvent) {
    e.preventDefault()
    if (readOnlySource) return
    const write: CredentialWrite = { material }
    const fieldErrors = validateCredentialWrite(write)
    setErrors(fieldErrors)
    if (fieldErrors.length) return
    setBusy(true)
    setFormError(null)
    try {
      await onSubmit(write)
      // Clear secret from the form after successful write; never echo it back.
      setMaterial(redactSecretEcho(material))
      setSubmitted(true)
    } catch (err) {
      setFormError(err instanceof Error ? err.message : copy("save failed"))
      // Keep material on failure so the operator can retry without retyping.
    } finally {
      setBusy(false)
    }
  }

  return (
    <form className="stack" onSubmit={handleSubmit} aria-busy={busy} data-testid="credential-form">
      <h3 className="wrap-anywhere">{existing?.meta.name ?? copy("New credential")}</h3>
      {readOnlySource ? (
        <p className="warn" role="status" data-testid="crd-readonly-warning">
          {copy("This resource is managed by a Kubernetes CRD (source.kind = crd). It is read-only here; change the CRD source for lasting edits.")}
        </p>
      ) : null}
      {existing ? (
        <div className="space-y-2 rounded-lg border border-slate-200 bg-slate-50 p-3 text-sm">
          <p className="muted">
            {copy("Credential ·")} {existing.meta.namespace} · <code>{existing.meta.revision}</code>
          </p>
          <p className="font-medium">{copy("Version metadata")}</p>
          <ul className="space-y-1">
            {existing.versions.map((v) => (
              <li className="muted wrap-anywhere" key={v.version}>
                <code>{v.version}</code> · <span className="badge badge-neutral">{v.status}</span>
                {v.maskedMetadata
                  ? Object.entries(v.maskedMetadata).map(([k, val]) => (
                      <span key={k}>
                        {' '}
                        · {k}=
                        <code data-testid="masked-meta">
                          {isRedactedMetadataValue(val) ? val : '[redacted]'}
                        </code>
                      </span>
                    ))
                  : null}
              </li>
            ))}
          </ul>
        </div>
      ) : null}
      <label>
        {copy("New credential material")}
        <input
          type="password"
          name="material"
          autoComplete="off"
          value={material}
          aria-describedby="credential-hint"
          disabled={locked}
          onChange={(ev) => {
            setMaterial(ev.target.value)
            if (submitted) setSubmitted(false)
          }}
          data-testid="credential-material"
        />
      </label>
      <p className="muted text-xs" id="credential-hint">{copy("Write-only. Material is not stored in the browser.")}</p>
      {errors.map((err) => (
        <p key={err.field} className="error" role="alert">
          {err.field}: {err.message}
        </p>
      ))}
      {formError ? (
        <p className="error" role="alert">
          {formError}
        </p>
      ) : null}
      {submitted ? (
        <p className="ok" role="status" data-testid="credential-cleared">
          {copy("Credential written and material cleared from the form. Enter new material above to rotate again.")}
        </p>
      ) : null}
      <div className="border-t border-slate-200 pt-3">
        <button type="submit" className="btn btn-primary" disabled={locked}>
          {busy ? copy("Writing…") : copy("Write credential version")}
        </button>
      </div>
    </form>
  )
}
