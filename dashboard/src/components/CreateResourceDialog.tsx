import { useEffect, useRef, useState, type FormEvent } from 'react'
import type { ListedResource } from '../api/types'
import { AdminAPIError } from '../api/client'
import { readResourceDraft, type NewResource, type NewResourceKind } from '../lib/createResource'
import { resourceKindLabels } from '../lib/resourceKey'

interface CreateResourceDialogProps {
  resources: ListedResource[]
  groups: string[]
  onCreate: (resource: NewResource) => Promise<void>
  onClose: () => void
}

export function CreateResourceDialog({ resources, groups, onCreate, onClose }: CreateResourceDialogProps) {
  const dialog = useRef<HTMLDialogElement>(null)
  const [kind, setKind] = useState<NewResourceKind>('entry')
  const [namespace, setNamespace] = useState('default')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const credential = kind === 'credential'

  useEffect(() => {
    const element = dialog.current
    if (!element) return
    const trigger = document.activeElement
    element.showModal()
    return () => {
      element.close()
      if (trigger instanceof HTMLElement && trigger.isConnected) trigger.focus()
    }
  }, [])

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (busy) return
    setError(null)
    setBusy(true)
    try {
      await onCreate(readResourceDraft(kind, new FormData(event.currentTarget)))
    } catch (err) {
      if (err instanceof AdminAPIError && err.status === 412) {
        setError('A resource with that name already exists. Choose a different name; nothing was overwritten.')
      } else if (credential && err instanceof AdminAPIError) {
        setError(err.status === 401 || err.status === 403
          ? 'Admin denied permission to create this credential.'
          : `Admin could not create the credential (HTTP ${err.status}).`)
      } else {
        setError(err instanceof Error ? err.message : 'Could not create the resource.')
      }
    } finally {
      setBusy(false)
    }
  }

  function localNames(type: NewResourceKind) {
    return resources.filter((item) => item.kind === type && item.meta.namespace === namespace.trim())
      .map((item) => item.meta.name)
  }

  return (
    <dialog
      ref={dialog}
      className="modal max-w-2xl"
      aria-labelledby="create-resource-title"
      aria-describedby="create-resource-help"
      onCancel={(event) => { event.preventDefault(); if (!busy) onClose() }}
    >
      <form className="stack gap-4" onSubmit={submit} aria-busy={busy}>
        <div>
          <h2 id="create-resource-title">New resource</h2>
          <p id="create-resource-help" className="muted mt-1">
            {credential
              ? 'Write a credential for a backend pool. It is not used by an active plan until you publish.'
              : 'Save a draft declaration. Preview and publish it separately to apply it to the gateway.'}
          </p>
        </div>
        <fieldset className="grid-2" disabled={busy}>
          <label className="sm:col-span-2">
            Resource type
            <select value={kind} onChange={(event) => { setKind(event.target.value as NewResourceKind); setError(null) }}>
              <option value="entry">{resourceKindLabels.entry}</option>
              <option value="pool">{resourceKindLabels.pool}</option>
              <option value="route">{resourceKindLabels.route}</option>
              <option value="credential">{resourceKindLabels.credential}</option>
            </select>
          </label>
          <label>
            Namespace
            <input name="namespace" required value={namespace} onChange={(event) => setNamespace(event.target.value)} />
          </label>
          <label key={kind}>
            Name
            <input name="name" required placeholder={kind === 'route' ? 'chat-route' : undefined} />
          </label>
          {kind === 'entry' ? <EntryFields groups={groups} /> : null}
          {kind === 'pool' ? <PoolFields credentials={localNames('credential')} /> : null}
          {kind === 'route' ? <RouteFields entries={localNames('entry')} pools={localNames('pool')} /> : null}
          {credential ? (
            <div className="space-y-1.5 sm:col-span-2">
              <label>
                Credential material
                <input name="material" type="password" autoComplete="off" spellCheck={false} required aria-describedby="create-material-help" />
              </label>
              <p id="create-material-help" className="muted text-xs">
                Enter the complete upstream Authorization value, including its scheme, such as Bearer. Material is write-only.
              </p>
            </div>
          ) : null}
        </fieldset>
        {error ? <p className="error" role="alert">{error}</p> : null}
        <div className="flex flex-wrap justify-end gap-2 border-t border-slate-200 pt-4">
          <button type="button" className="btn" onClick={onClose} disabled={busy}>Cancel</button>
          <button type="submit" className="btn btn-primary" disabled={busy}>
            {busy ? 'Saving…' : credential ? 'Create credential' : 'Save draft'}
          </button>
        </div>
      </form>
    </dialog>
  )
}

function EntryFields({ groups }: { groups: string[] }) {
  const [auth, setAuth] = useState('')
  const defaultGroup = groups.length === 1 ? groups[0] : groups.find((group) => group === 'default') ?? (groups.length ? '' : 'default')
  return (
    <>
      <NameSuggestions label="Release group" field="releaseGroup" values={groups} defaultValue={defaultGroup} required />
      <label>Listener<input name="listener" defaultValue="data" required /></label>
      <label>Host<input name="host" placeholder="chat.example.test" required /></label>
      <label>Path prefix<input name="pathPrefix" defaultValue="/" required /></label>
      <label>
        Match mode
        <select name="matchMode">
          <option value="by_model">By model</option>
          <option value="by_path">By path</option>
          <option value="passthrough">Passthrough</option>
        </select>
      </label>
      <label>Protocol plugin<input name="protocol" defaultValue="openai-chat@builtin" required /></label>
      <label className="sm:col-span-2">
        Caller authentication
        <select name="callerAuth" value={auth} onChange={(event) => setAuth(event.target.value)} required>
          <option value="">Choose caller access</option>
          <option value="plugin">Use a registered authentication plugin</option>
          <option value="anonymous">No authentication (anonymous)</option>
        </select>
      </label>
      {auth === 'plugin' ? (
        <label className="sm:col-span-2">
          Authentication plugin
          <input name="authPlugin" placeholder="my-auth@v1" required />
          <span className="muted text-xs">Use a plugin that does not require inline secrets or per-entry configuration.</span>
        </label>
      ) : null}
    </>
  )
}

function PoolFields({ credentials }: { credentials: string[] }) {
  return (
    <>
      <label>
        Pool type
        <select name="poolKind">
          <option value="self_hosted">Self-hosted</option>
          <option value="external">External API</option>
        </select>
      </label>
      <label>Protocol plugin<input name="protocol" defaultValue="openai-chat@builtin" required /></label>
      <label className="sm:col-span-2">
        Endpoint URL
        <input name="endpoint" type="url" placeholder="https://models.example.test" required />
      </label>
      <label>Upstream model<input name="upstreamModel" placeholder="Optional" /></label>
      <NameSuggestions label="Credential name" field="credentialRef" values={credentials} placeholder="Optional — no upstream authentication" />
      <label>Operation ID<input name="operation" defaultValue="openai.chat" required /></label>
      <label className="flex items-center gap-2 self-end pb-2">
        <input name="streaming" type="checkbox" className="size-4 min-h-0 w-4 accent-accent" />
        Supports streaming
      </label>
    </>
  )
}

function RouteFields({ entries, pools }: { entries: string[]; pools: string[] }) {
  return (
    <>
      <NameSuggestions label="Entry name" field="entry" values={entries} required />
      <NameSuggestions label="Backend pool name" field="pool" values={pools} required />
      <label>Model name<input name="model" placeholder="Public model name" /></label>
      <label>Route key<input name="routeKey" placeholder="Optional if model name is set" /></label>
      <label>Operation ID<input name="operation" defaultValue="openai.chat" required /></label>
      <p className="muted self-end pb-2 text-xs">Entry and pool must be in the same namespace as the route.</p>
    </>
  )
}

function NameSuggestions({ label, field, values, defaultValue, placeholder, required }: {
  label: string
  field: string
  values: string[]
  defaultValue?: string
  placeholder?: string
  required?: boolean
}) {
  const list = `new-resource-${field}-options`
  return (
    <label>
      {label}
      <input name={field} list={list} defaultValue={defaultValue} placeholder={placeholder} required={required} />
      <datalist id={list}>{values.map((value) => <option key={value} value={value} />)}</datalist>
    </label>
  )
}
