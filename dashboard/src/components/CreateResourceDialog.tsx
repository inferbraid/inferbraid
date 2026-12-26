import { useFormCopy } from './formCopy'
import { useEffect, useRef, useState, type FormEvent } from 'react'
import type { BuiltinPluginInfo, ListedResource } from '../api/types'
import { AdminAPIError } from '../api/client'
import {
  builtinAuthPlugins,
  builtinObserverPlugins,
  knownNamespaces,
  l1Presets,
  l2Presets,
  namesInNamespace,
} from '../lib/catalog'
import type { StagePipeline } from '../api/types'
import { CallerAuthCreateFields } from './CallerAuthFields'
import { L2StageEditor } from './L2StageEditor'
import { readResourceDraft, type NewResource, type NewResourceKind } from '../lib/createResource'
import { authPlugins, mountActive, observerPlugins } from '../lib/pluginSchema'
import { resourceKindLabels } from '../lib/resourceKey'
import { isHostManagedMount } from './common/hostManaged'
import { NameSelect } from './NameSelect'

const FIXED_LISTENER = 'data'
const FIXED_PROTOCOL = 'openai-chat@builtin'
const FIXED_OPERATION = 'openai.chat'

interface CreateResourceDialogProps {
  resources: ListedResource[]
  groups: string[]
  builtinPlugins?: BuiltinPluginInfo[]
  initialKind?: NewResourceKind
  /** Prefill the owning entry when creating a route from an entry row. */
  initialEntryId?: string
  onCreate: (resource: NewResource) => Promise<void>
  onClose: () => void
}

export function CreateResourceDialog({
  resources, groups, builtinPlugins, initialKind = 'entry', initialEntryId, onCreate, onClose,
}: CreateResourceDialogProps) {
  const { copy, known } = useFormCopy()
  const dialog = useRef<HTMLDialogElement>(null)
  const [kind, setKind] = useState<NewResourceKind>(initialKind)
  const namespaces = knownNamespaces(resources)
  const [namespace, setNamespace] = useState(namespaces.includes('default') ? 'default' : namespaces[0] ?? 'default')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const credential = kind === 'credential'
  const entries = namesInNamespace(resources, 'entry', namespace)
  const pools = namesInNamespace(resources, 'pool', namespace)
  const credentials = namesInNamespace(resources, 'credential', namespace)
  const routeBlocked = kind === 'route' && (entries.length === 0 || pools.length === 0)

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
        setError(copy("A resource with that name already exists. Choose a different name; nothing was overwritten."))
      } else if (credential && err instanceof AdminAPIError) {
        setError(err.status === 401 || err.status === 403
          ? copy("Admin denied permission to create this credential.")
          : copy("Admin could not create the credential (HTTP {0}).", err.status))
      } else {
        setError(err instanceof Error ? err.message : copy("Could not create the resource."))
      }
    } finally {
      setBusy(false)
    }
  }

  return (
    <dialog
      ref={dialog}
      className="modal modal-wide"
      aria-labelledby="create-resource-title"
      aria-describedby="create-resource-help"
      onCancel={(event) => { event.preventDefault(); if (!busy) onClose() }}
    >
      <form className="stack gap-4" onSubmit={submit} aria-busy={busy}>
        <div>
          <h2 id="create-resource-title">{copy("New resource")}</h2>
          <p id="create-resource-help" className="muted mt-1">
            {credential
              ? copy("Write a credential for a backend pool. It is not used by an active plan until you publish.")
              : copy("Only the fields you need are shown. Listener, protocol, and operation defaults are fixed for the local OpenAI-compatible path.")}
          </p>
        </div>
        <fieldset className="grid-2" disabled={busy}>
          <label className="sm:col-span-2">
            {copy("Resource type")}
            <select value={kind} onChange={(event) => { setKind(event.target.value as NewResourceKind); setError(null) }}>
              <option value="entry">{known(resourceKindLabels.entry)}</option>
              <option value="pool">{known(resourceKindLabels.pool)}</option>
              <option value="route">{known(resourceKindLabels.route)}</option>
              <option value="credential">{known(resourceKindLabels.credential)}</option>
            </select>
          </label>
          <label>
            {copy("Namespace")}
            <select className="min-w-0 max-w-full" name="namespace" required value={namespace} onChange={(event) => setNamespace(event.target.value)}>
              {namespaces.map((item) => <option key={item} value={item}>{item}</option>)}
            </select>
          </label>
          <label key={kind}>
            {copy("Name")}
            <input name="name" required placeholder={kind === 'route' ? 'chat-route' : undefined} />
          </label>
          {kind === 'entry' ? <EntryFields groups={groups} builtinPlugins={builtinPlugins} /> : null}
          {kind === 'pool' ? <PoolFields credentials={credentials} builtinPlugins={builtinPlugins} /> : null}
          {kind === 'route' ? <RouteFields entries={entries} pools={pools} initialEntryId={initialEntryId} /> : null}
          {credential ? (
            <div className="space-y-1.5 sm:col-span-2">
              <label>
                {copy("Credential material")}
                <input name="material" type="password" autoComplete="off" spellCheck={false} required aria-describedby="create-material-help" />
              </label>
              <p id="create-material-help" className="muted text-xs">
                {copy("Full upstream Authorization value, including the scheme (for example Bearer …). Write-only.")}
              </p>
            </div>
          ) : null}
        </fieldset>
        {routeBlocked ? (
          <p className="warn" role="status">{copy("Create an entry and a backend pool in this namespace before adding a route.")}</p>
        ) : null}
        {error ? <p className="error" role="alert">{error}</p> : null}
        <div className="flex flex-wrap justify-end gap-2 border-t border-slate-200 pt-4">
          <button type="button" className="btn" onClick={onClose} disabled={busy}>{copy("Cancel")}</button>
          <button type="submit" className="btn btn-primary" disabled={busy || routeBlocked}>
            {busy ? copy("Saving…") : credential ? copy("Create credential") : copy("Save draft")}
          </button>
        </div>
      </form>
    </dialog>
  )
}

function pickDefaultGroup(groups: string[]): string {
  return groups.find((group) => group === 'local')
    ?? groups.find((group) => group === 'default')
    ?? (groups.length === 1 ? groups[0] : '')
    ?? 'default'
}

function EntryFields({ groups, builtinPlugins }: { groups: string[]; builtinPlugins?: BuiltinPluginInfo[] }) {
  const { copy } = useFormCopy()
  const dynamicAuth = authPlugins(builtinPlugins).map(mountActive)
  const dynamicObservers = observerPlugins(builtinPlugins).map(mountActive)
  const authOptions = dynamicAuth.length ? dynamicAuth : [...builtinAuthPlugins]
  const observerOptions = (dynamicObservers.length ? dynamicObservers : [...builtinObserverPlugins])
    .filter((item) => !isHostManagedMount(item))
  const [auth, setAuth] = useState('global-api-key')
  const [plugin, setPlugin] = useState<string>(authOptions[0])
  const defaultGroup = pickDefaultGroup(groups)
  const showGroup = groups.length > 1
  return (
    <>
      <input type="hidden" name="listener" value={FIXED_LISTENER} />
      <input type="hidden" name="protocol" value={FIXED_PROTOCOL} />
      <input type="hidden" name="pathPrefix" value="/" />
      <input type="hidden" name="matchMode" value="by_model" />
      {showGroup ? (
        <label className="sm:col-span-2">
          {copy("Publish ring")}
          <select name="releaseGroup" defaultValue={defaultGroup} required>
            <option value="">{copy("Select a ring")}</option>
            {groups.map((group) => <option key={group} value={group}>{group}</option>)}
          </select>
          <span className="muted text-xs">{copy("Must match the data-plane --release-group (for example local).")}</span>
        </label>
      ) : (
        <input type="hidden" name="releaseGroup" value={defaultGroup || 'default'} />
      )}
      <div className="sm:col-span-2 stack">
        <label>
          {copy("Host")}
          <input name="host" placeholder={copy("* or chat.example.test")} defaultValue="*" required />
        </label>
        <p className="hint">{copy("Use")} <code>*</code> {copy("unless callers must hit a specific Host header.")}</p>
      </div>
      <label className="sm:col-span-2">
        {copy("Caller authentication")}
        <select name="callerAuth" value={auth} onChange={(event) => setAuth(event.target.value)} required>
          <option value="global-api-key">{copy("Namespace Caller API keys (recommended, hot-synced)")}</option>
          <option value="plugin">{copy("Custom / inline authentication plugin")}</option>
          <option value="anonymous">{copy("Trusted ingress — anonymous callers")}</option>
        </select>
      </label>
      {auth === 'global-api-key' ? (
        <p className="muted rounded-lg border border-indigo-200 bg-indigo-50/70 px-3 py-2 text-xs text-indigo-950 sm:col-span-2">
          {copy("Keys managed in")} <strong>{copy("Caller API keys")}</strong> {copy("authenticate requests to this entry immediately — no need to store keys per entry or republish when rotating keys.")}
        </p>
      ) : null}
      {auth === 'plugin' ? (
        <>
          <label className="sm:col-span-2">
            {copy("Authentication plugin")}
            <select name="authPlugin" value={plugin} onChange={(event) => setPlugin(event.target.value)} required>
              {authOptions.map((item) => <option key={item} value={item}>{item}</option>)}
            </select>
          </label>
          <CallerAuthCreateFields plugin={plugin} />
        </>
      ) : null}
      <fieldset className="choice-card sm:col-span-2">
        <legend>{copy("Observers")}</legend>
        <p className="hint">{copy("Optional async logging/metrics. Leave access-log on to see request lines in the gateway log.")}</p>
        <div className="stack gap-2">
          {observerOptions.map((item) => (
            <label key={item} className="choice">
              <input type="checkbox" name="observer" value={item} defaultChecked={item === 'access-log@builtin'} />
              <span><code>{item}</code></span>
            </label>
          ))}
        </div>
      </fieldset>
      <p className="muted sm:col-span-2 text-xs">
        {copy("Fixed: listener")} <code>{FIXED_LISTENER}</code>{copy(", protocol")} <code>{FIXED_PROTOCOL}</code>{copy(", match by model, path")} <code>/</code>
        {!showGroup ? <> {copy("· publish ring")} <code>{defaultGroup || 'default'}</code></> : null}.
      </p>
    </>
  )
}

function PoolFields({ credentials, builtinPlugins }: { credentials: string[]; builtinPlugins?: BuiltinPluginInfo[] }) {
  const { copy } = useFormCopy()
  const [poolKind, setPoolKind] = useState('self_hosted')
  const [l2Pipeline, setL2Pipeline] = useState<StagePipeline>(
    () => JSON.parse(JSON.stringify(l2Presets[0].pipeline)) as StagePipeline,
  )
  return (
    <>
      <input type="hidden" name="protocol" value={FIXED_PROTOCOL} />
      <input type="hidden" name="operation" value={FIXED_OPERATION} />
      <input type="hidden" name="streaming" value="on" />
      <input type="hidden" name="l2Pipeline" value={JSON.stringify(l2Pipeline)} />
      <label>
        {copy("Pool type")}
        <select name="poolKind" value={poolKind} onChange={(event) => setPoolKind(event.target.value)} data-testid="field-create-pool-kind">
          <option value="self_hosted">{copy("Self-hosted")}</option>
          <option value="external">{copy("External API")}</option>
        </select>
      </label>
      {poolKind === 'self_hosted' ? (
        <div className="sm:col-span-2">
          <L2StageEditor pipeline={l2Pipeline} builtinPlugins={builtinPlugins} onChange={setL2Pipeline} />
        </div>
      ) : (
        <p className="sm:col-span-2 warn text-xs" data-testid="l2-external-hint">
          {copy("External API pools skip L2. Switch Pool type to")} <strong>{copy("Self-hosted")}</strong> {copy("to choose L2 plugins.")}
        </p>
      )}
      <label>
        {copy("Upstream model")}
        <input name="upstreamModel" placeholder={copy("Optional rewrite")} />
      </label>
      <label className="sm:col-span-2">
        {copy("Endpoint URL")}
        <input name="endpoint" type="url" placeholder="https://models.example.test/v1" required />
      </label>
      <NameSelect
        label={copy("Credential name")}
        name="credentialRef"
        values={credentials}
        allowEmpty
        emptyLabel={copy("No upstream authentication")}
        hint={credentials.length === 0 ? copy("No credentials in this namespace yet. Leave empty, or create one first.") : undefined}
      />
      <p className="muted self-end pb-2 text-xs">
        {copy("Fixed: protocol")} <code>{FIXED_PROTOCOL}</code>{copy(", operation")} <code>{FIXED_OPERATION}</code>{copy(", streaming on.")}
      </p>
    </>
  )
}

function RouteFields({ entries, pools, initialEntryId }: { entries: string[]; pools: string[]; initialEntryId?: string }) {
  const { copy, known } = useFormCopy()
  const [l1Preset, setL1Preset] = useState(l1Presets[0].id)
  return (
    <>
      <input type="hidden" name="operation" value={FIXED_OPERATION} />
      <NameSelect
        label={copy("Entry name")}
        name="entry"
        values={entries}
        defaultValue={initialEntryId}
        required
        emptyLabel={copy("Create an entry first")}
        hint={entries.length === 0 ? copy("This namespace has no entries.") : undefined}
      />
      <NameSelect
        label={copy("Backend pool name")}
        name="pool"
        values={pools}
        required
        emptyLabel={copy("Create a backend pool first")}
        hint={pools.length === 0 ? copy("This namespace has no backend pools.") : undefined}
      />
      <label className="sm:col-span-2">
        {copy("Model name")}
        <input name="model" placeholder={copy("Name callers send in the request body")} required />
      </label>
      <label>
        {copy("L1 scheduling")}
        <select name="l1Preset" value={l1Preset} onChange={(event) => setL1Preset(event.target.value)}>
          {l1Presets.map((preset) => (
            <option key={preset.id} value={preset.id}>{known(preset.label)}</option>
          ))}
        </select>
      </label>
      {l1Preset === 'weights-failover' ? (
        <label>
          {copy("Failover max attempts")}
          <input name="failoverMaxAttempts" type="number" min={1} max={8} defaultValue={2} />
        </label>
      ) : (
        <input type="hidden" name="failoverMaxAttempts" value="2" />
      )}
      <p className="muted sm:col-span-2 text-xs">
        {copy("This is the routing policy: model → pool under the entry. Operation fixed to")} <code>{FIXED_OPERATION}</code>.
      </p>
    </>
  )
}
