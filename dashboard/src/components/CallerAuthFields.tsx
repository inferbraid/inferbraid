import { useState, type Dispatch, type SetStateAction } from 'react'
import type { ApiKeyRow, ForwardAuthDraft, JwtDraft } from '../lib/authConfig'

/** Uncontrolled fields for the create dialog and the routing wizard. */
export function CallerAuthCreateFields({ plugin }: { plugin: string }) {
  if (plugin === 'api-key@builtin') {
    return (
      <>
        <label className="sm:col-span-2">
          Caller key
          <input name="apiKey" type="password" autoComplete="off" spellCheck={false} required aria-describedby="caller-key-help" />
        </label>
        <p id="caller-key-help" className="muted -mt-2 text-xs sm:col-span-2">
          Callers send this as <code>Authorization: Bearer …</code>. It is not the upstream credential.
        </p>
        <label className="sm:col-span-2">
          Caller identity
          <input name="apiKeySubject" placeholder="alice" required aria-describedby="caller-identity-help" />
        </label>
        <p id="caller-identity-help" className="muted -mt-2 text-xs sm:col-span-2">
          Name recorded on the request after this key is accepted.
        </p>
      </>
    )
  }
  if (plugin === 'jwt@builtin') return <JwtCreateFields />
  if (plugin === 'forward-auth@builtin') {
    return (
      <>
        <label className="sm:col-span-2">
          Auth service URL
          <input name="forwardAuthUrl" type="url" placeholder="https://auth.example.test/verify" required />
        </label>
        <label className="sm:col-span-2">
          Subject response header
          <input name="forwardSubjectHeader" defaultValue="X-Auth-User" required aria-describedby="forward-subject-help" />
        </label>
        <p id="forward-subject-help" className="muted -mt-2 text-xs sm:col-span-2">Header on the auth service response that becomes the caller identity.</p>
      </>
    )
  }
  return <p className="muted text-xs sm:col-span-2">This plugin name is saved without extra fields. Add its config through the Admin API if it needs any.</p>
}

function JwtCreateFields() {
  const [algorithm, setAlgorithm] = useState('HS256')
  return (
    <>
      <label>
        Token issuer
        <input name="jwtIssuer" placeholder="https://issuer.example.test" required />
      </label>
      <label>
        Signature algorithm
        <select name="jwtAlgorithm" value={algorithm} onChange={(event) => setAlgorithm(event.target.value)}>
          <option value="HS256">HS256</option>
          <option value="RS256">RS256</option>
        </select>
      </label>
      {algorithm === 'RS256' ? (
        <label className="sm:col-span-2">
          RSA public key PEM
          <textarea name="jwtRsaPublicKey" className="min-h-24 w-full rounded-lg border border-slate-300 px-3 py-2 font-mono text-xs" spellCheck={false} required />
        </label>
      ) : (
        <label className="sm:col-span-2">
          HMAC secret
          <input name="jwtHmacSecret" type="password" autoComplete="off" spellCheck={false} required />
        </label>
      )}
    </>
  )
}

export function CallerAuthEditor({
  plugin, rows, useGlobalKeys = false, onUseGlobalKeys, onRows, jwt, onJwt, forward, onForward, disabled,
}: {
  plugin: string
  rows: ApiKeyRow[]
  useGlobalKeys?: boolean
  onUseGlobalKeys?: (value: boolean) => void
  onRows: Dispatch<SetStateAction<ApiKeyRow[]>>
  jwt: JwtDraft
  onJwt: Dispatch<SetStateAction<JwtDraft>>
  forward: ForwardAuthDraft
  onForward: Dispatch<SetStateAction<ForwardAuthDraft>>
  disabled?: boolean
}) {
  if (plugin === 'api-key@builtin') {
    const hasInlineRows = rows.some((row) => row.id || row.secret || row.subject)
    return (
      <div className="stack">
        {onUseGlobalKeys ? (
          <div className="choice-card">
            <label className="choice">
              <input
                type="checkbox"
                checked={useGlobalKeys}
                disabled={disabled}
                data-testid="field-entry-use-global-keys"
                onChange={(event) => onUseGlobalKeys(event.target.checked)}
              />
              <span>
                <strong>Use namespace Caller API keys</strong> (recommended — hot-synced immediately from the Caller API keys page without republishing)
              </span>
            </label>
          </div>
        ) : null}
        {(!useGlobalKeys || hasInlineRows) ? (
          <>
            <p className="muted text-xs">
              {useGlobalKeys
                ? 'Legacy entry-local keys below remain active alongside namespace Caller API keys. Remove them if you have migrated to Caller API keys.'
                : <>Callers send <code>Authorization: Bearer …</code>. Saved keys are never read back; leave the box empty to keep a binding and type a new key to rotate it. This is separate from the upstream credential.</>}
            </p>
            {rows.map((row, index) => (
              <div className="grid gap-3 sm:grid-cols-2" key={index}>
                <label>
                  {index === 0 ? 'Caller key' : `Caller key ${index + 1}`}
                  <input
                    type="password"
                    autoComplete="off"
                    spellCheck={false}
                    disabled={disabled}
                    value={row.secret}
                    placeholder={row.id ? 'Saved — type a new key to rotate it' : ''}
                    onChange={(event) => onRows((current) => current.map((item, itemIndex) => (
                      itemIndex === index ? { ...item, secret: event.target.value } : item
                    )))}
                  />
                </label>
                <label>
                  {index === 0 ? 'Caller identity' : `Caller identity ${index + 1}`}
                  <input
                    disabled={disabled}
                    value={row.subject}
                    placeholder="alice"
                    onChange={(event) => onRows((current) => current.map((item, itemIndex) => (
                      itemIndex === index ? { ...item, subject: event.target.value } : item
                    )))}
                  />
                </label>
                {(rows.length > 1 || useGlobalKeys) ? (
                  <button
                    type="button"
                    className="btn sm:col-span-2"
                    disabled={disabled}
                    onClick={() => onRows((current) => current.filter((_, itemIndex) => itemIndex !== index))}
                  >
                    Remove key
                  </button>
                ) : null}
              </div>
            ))}
            <button
              type="button"
              className="btn"
              disabled={disabled}
              onClick={() => onRows((current) => [...current, { secret: '', subject: '' }])}
            >
              Add caller key
            </button>
          </>
        ) : null}
      </div>
    )
  }
  if (plugin === 'jwt@builtin') {
    return (
      <div className="stack">
        <label>
          Token issuer
          <input
            disabled={disabled}
            value={jwt.issuer}
            placeholder="https://issuer.example.test"
            onChange={(event) => onJwt((current) => ({ ...current, issuer: event.target.value }))}
          />
        </label>
        <label>
          Signature algorithm
          <select
            disabled={disabled}
            value={jwt.algorithm}
            onChange={(event) => onJwt((current) => ({
              ...current,
              algorithm: event.target.value === 'RS256' ? 'RS256' : 'HS256',
            }))}
          >
            <option value="HS256">HS256</option>
            <option value="RS256">RS256</option>
          </select>
        </label>
        {jwt.algorithm === 'RS256' ? (
          <label>
            RSA public key PEM
            <textarea
              className="min-h-24 w-full rounded-lg border border-slate-300 px-3 py-2 font-mono text-xs"
              disabled={disabled}
              spellCheck={false}
              value={jwt.rsaPublicKeyPEM}
              onChange={(event) => onJwt((current) => ({ ...current, rsaPublicKeyPEM: event.target.value }))}
            />
          </label>
        ) : (
          <label>
            HMAC secret
            <input
              type="password"
              autoComplete="off"
              spellCheck={false}
              disabled={disabled}
              value={jwt.hmacSecret}
              placeholder="Saved — leave empty to keep, type to rotate"
              onChange={(event) => onJwt((current) => ({ ...current, hmacSecret: event.target.value }))}
            />
          </label>
        )}
      </div>
    )
  }
  if (plugin === 'forward-auth@builtin') {
    return (
      <div className="stack">
        <label>
          Auth service URL
          <input
            type="url"
            disabled={disabled}
            value={forward.url}
            placeholder="https://auth.example.test/verify"
            onChange={(event) => onForward((current) => ({ ...current, url: event.target.value }))}
          />
        </label>
        <label>
          Subject response header
          <input
            disabled={disabled}
            value={forward.subjectHeader}
            onChange={(event) => onForward((current) => ({ ...current, subjectHeader: event.target.value }))}
          />
          <span className="muted text-xs">Header on the auth service response that becomes the caller identity.</span>
        </label>
      </div>
    )
  }
  return <p className="muted text-xs">This plugin name is saved as-is. Add its config through the Admin API if it needs any.</p>
}
