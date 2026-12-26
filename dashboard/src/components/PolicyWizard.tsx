import { useFormCopy } from './formCopy'
import { useEffect, useRef, useState, type FormEvent } from 'react'
import { Check, ChevronRight } from 'lucide-react'
import type { BuiltinPluginInfo, ListedResource } from '../api/types'
import { AdminAPIError } from '../api/client'
import { builtinAuthPlugins, builtinObserverPlugins, l2Presets, namesInNamespace } from '../lib/catalog'
import type { StagePipeline } from '../api/types'
import { readResourceDraft, type NewResource } from '../lib/createResource'
import { authPlugins, mountActive, observerPlugins } from '../lib/pluginSchema'
import { CallerAuthCreateFields } from './CallerAuthFields'
import { isHostManagedMount } from './common/hostManaged'
import { L2StageEditor } from './L2StageEditor'
import { NameSelect } from './NameSelect'

const steps = [
  { id: 'credential', title: 'Credential', optional: true, help: 'Optional upstream Authorization value for the backend pool.' },
  { id: 'pool', title: 'Backend pool', optional: false, help: 'Where inference traffic is sent (one static endpoint).' },
  { id: 'entry', title: 'Entry', optional: false, help: 'Host callers use. Leave authentication off, or require a caller API key. That key is not the upstream credential.' },
  { id: 'route', title: 'Model route', optional: false, help: 'Routing policy: which model maps to which pool under the entry.' },
  { id: 'publish', title: 'Publish', optional: false, help: 'Drafts are inactive until you preview and publish a release.' },
] as const

type StepId = (typeof steps)[number]['id']

interface PolicyWizardProps {
  resources: ListedResource[]
  groups: string[]
  builtinPlugins?: BuiltinPluginInfo[]
  onCreate: (resource: NewResource) => Promise<void>
  onGoPublish: () => void
  onClose: () => void
}

export function PolicyWizard({ resources, groups, builtinPlugins, onCreate, onGoPublish, onClose }: PolicyWizardProps) {
  const { copy, known } = useFormCopy()
  const dialog = useRef<HTMLDialogElement>(null)
  const [stepIndex, setStepIndex] = useState(0)
  const [namespace, setNamespace] = useState('default')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [done, setDone] = useState<Partial<Record<StepId, string>>>({})
  const [skipCredential, setSkipCredential] = useState(false)
  const [poolKind, setPoolKind] = useState('self_hosted')
  const [l2Pipeline, setL2Pipeline] = useState<StagePipeline>(
    () => JSON.parse(JSON.stringify(l2Presets[0].pipeline)) as StagePipeline,
  )
  const step = steps[stepIndex]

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

  function localNames(kind: 'credential' | 'pool' | 'entry') {
    return namesInNamespace(resources, kind, namespace)
  }

  async function submitStep(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (busy || step.id === 'publish') return
    setError(null)
    setBusy(true)
    try {
      if (step.id === 'credential' && skipCredential) {
        setDone((prev) => ({ ...prev, credential: '(skipped)' }))
        setStepIndex((i) => i + 1)
        return
      }
      const fields = new FormData(event.currentTarget)
      fields.set('namespace', namespace)
      if (step.id === 'pool' && done.credential && done.credential !== '(skipped)') {
        fields.set('credentialRef', done.credential)
      }
      if (step.id === 'route') {
        fields.set('entry', done.entry ?? '')
        fields.set('pool', done.pool ?? '')
      }
      const resource = readResourceDraft(step.id, fields)
      await onCreate(resource)
      setDone((prev) => ({ ...prev, [step.id]: resource.name }))
      setStepIndex((i) => i + 1)
    } catch (err) {
      if (err instanceof AdminAPIError && err.status === 412) {
        setError(copy("A resource with that name already exists. Choose a different name."))
      } else {
        setError(err instanceof Error ? err.message : copy("Could not save this step."))
      }
    } finally {
      setBusy(false)
    }
  }

  return (
    <dialog
      ref={dialog}
      className="modal modal-wide"
      aria-labelledby="policy-wizard-title"
      onCancel={(event) => { event.preventDefault(); if (!busy) onClose() }}
    >
      <div className="stack gap-4" data-testid="policy-wizard">
        <div>
          <h2 id="policy-wizard-title">{copy("Add routing policy")}</h2>
          <p className="muted mt-1">
            {copy("Guided setup for a basic route. Each step saves a draft; traffic changes only after Publish.")}
          </p>
        </div>
        <ol className="flex flex-wrap gap-2" aria-label={copy("Wizard steps")}>
          {steps.map((item, index) => {
            const active = index === stepIndex
            const complete = Boolean(done[item.id]) || (item.id === 'credential' && skipCredential && index < stepIndex)
            return (
              <li
                key={item.id}
                className={`inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1 text-xs font-medium ${
                  active ? 'border-accent bg-indigo-50 text-accent' : complete ? 'border-emerald-200 bg-emerald-50 text-emerald-800' : 'border-slate-200 text-slate-600'
                }`}
              >
                {complete ? <Check size={12} aria-hidden="true" /> : <span className="tabular-nums">{index + 1}</span>}
                {known(item.title)}
                {item.optional ? <span className="font-normal opacity-70">{copy("(optional)")}</span> : null}
              </li>
            )
          })}
        </ol>

        {step.id === 'publish' ? (
          <div className="stack">
            <p className="banner">
              {copy("Drafts ready")}{done.route ? <> {copy("for route")} <code>{namespace}/{done.route}</code></> : null}.
              Open Publish, run Preview to lock the selection, then Publish.
            </p>
            <ul className="muted space-y-1 text-sm">
              {done.credential && done.credential !== '(skipped)' ? <li>{copy("Credential:")} {done.credential}</li> : null}
              {done.pool ? <li>{copy("Pool:")} {done.pool}</li> : null}
              {done.entry ? <li>{copy("Entry:")} {done.entry}</li> : null}
              {done.route ? <li>{copy("Route:")} {done.route}</li> : null}
            </ul>
            <div className="flex flex-wrap justify-end gap-2 border-t border-slate-200 pt-4">
              <button type="button" className="btn" onClick={onClose}>{copy("Stay on Resources")}</button>
              <button
                type="button"
                className="btn btn-primary"
                data-testid="wizard-go-publish"
                onClick={() => { onClose(); onGoPublish() }}
              >
                {copy("Go to Publish")} <ChevronRight size={15} aria-hidden="true" />
              </button>
            </div>
          </div>
        ) : (
          <form className="stack gap-4" onSubmit={submitStep} aria-busy={busy}>
            <p className="muted text-sm">{known(step.help)}</p>
            <fieldset className="grid-2" disabled={busy}>
              <label>
                {copy("Namespace")}
                <input required list="policy-namespaces" value={namespace} onChange={(e) => setNamespace(e.target.value)} />
                <datalist id="policy-namespaces">
                  {Array.from(new Set(resources.map(resource => resource.meta.namespace))).map(name => <option key={name} value={name} />)}
                </datalist>
              </label>
              {step.id === 'credential' ? (
                <>
                  <label>
                    {copy("Credential name")}
                    <input name="name" required defaultValue="upstream-key" />
                  </label>
                  <label className="sm:col-span-2">
                    {copy("Credential material")}
                    <input name="material" type="password" autoComplete="off" spellCheck={false} required={!skipCredential} disabled={skipCredential} />
                  </label>
                  <label className="choice sm:col-span-2">
                    <input
                      type="checkbox"
                      checked={skipCredential}
                      onChange={(e) => setSkipCredential(e.target.checked)}
                    />
                    <span>{copy("Skip credential (no upstream authentication)")}</span>
                  </label>
                </>
              ) : null}
              {step.id === 'pool' ? (
                <>
                  <label>
                    {copy("Pool name")}
                    <input name="name" required defaultValue="backend" />
                  </label>
                  <input type="hidden" name="poolKind" value={poolKind} />
                  <input type="hidden" name="l2Pipeline" value={JSON.stringify(l2Pipeline)} />
                  <input type="hidden" name="protocol" value="openai-chat@builtin" />
                  <input type="hidden" name="operation" value="openai.chat" />
                  <input type="hidden" name="streaming" value="on" />
                  <label>
                    {copy("Pool type")}
                    <select value={poolKind} onChange={(event) => setPoolKind(event.target.value)}>
                      <option value="self_hosted">{copy("Self-hosted")}</option>
                      <option value="external">{copy("External API")}</option>
                    </select>
                  </label>
                  {poolKind === 'self_hosted' ? (
                    <div className="sm:col-span-2">
                      <L2StageEditor pipeline={l2Pipeline} builtinPlugins={builtinPlugins} onChange={setL2Pipeline} />
                    </div>
                  ) : (
                    <p className="sm:col-span-2 warn text-xs">
                      {copy("External API pools skip L2. Switch to Self-hosted to choose L2 plugins.")}
                    </p>
                  )}
                  {done.credential && done.credential !== '(skipped)' ? (
                    <input type="hidden" name="credentialRef" value={done.credential} />
                  ) : null}
                  <label className="sm:col-span-2">
                    {copy("Endpoint URL")}
                    <input name="endpoint" type="url" required placeholder="https://models.example.test/v1" />
                  </label>
                  <label>
                    {copy("Upstream model")}
                    <input name="upstreamModel" placeholder={copy("Optional")} />
                  </label>
                  {!done.credential || done.credential === '(skipped)' ? (
                    <NameSelect
                      label={copy("Credential name")}
                      name="credentialRef"
                      values={localNames('credential')}
                      allowEmpty
                      emptyLabel={copy("No upstream authentication")}
                    />
                  ) : (
                    <p className="muted self-end pb-2 text-xs sm:col-span-1">{copy("Uses credential")} <code>{done.credential}</code></p>
                  )}
                </>
              ) : null}
              {step.id === 'entry' ? <WizardEntryFields groups={groups} builtinPlugins={builtinPlugins} /> : null}
              {step.id === 'route' ? (
                <>
                  <label>
                    {copy("Route name")}
                    <input name="name" required defaultValue="chat-route" />
                  </label>
                  <label>
                    {copy("Model name")}
                    <input name="model" required placeholder={copy("Public model name callers send")} />
                  </label>
                  <input type="hidden" name="operation" value="openai.chat" />
                  <label className="sm:col-span-2">
                    {copy("L1 scheduling")}
                    <select name="l1Preset" defaultValue="weights">
                      <option value="weights">{copy("Weighted pool select")}</option>
                      <option value="weights-failover">{copy("Weighted + failover")}</option>
                    </select>
                  </label>
                  <input type="hidden" name="failoverMaxAttempts" value="2" />
                  <p className="muted sm:col-span-2 text-xs">
                    {copy("Links entry")} <code>{done.entry}</code> {copy("→ pool")} <code>{done.pool}</code> {copy("in namespace")} <code>{namespace}</code>.
                  </p>
                </>
              ) : null}
            </fieldset>
            {error ? <p className="error" role="alert">{error}</p> : null}
            <div className="flex flex-wrap justify-between gap-2 border-t border-slate-200 pt-4">
              <button type="button" className="btn" disabled={busy || stepIndex === 0} onClick={() => { setError(null); setStepIndex((i) => i - 1) }}>
                {copy("Back")}
              </button>
              <div className="flex flex-wrap gap-2">
                <button type="button" className="btn" onClick={onClose} disabled={busy}>{copy("Cancel")}</button>
                <button type="submit" className="btn btn-primary" disabled={busy}>
                  {busy ? copy("Saving…") : step.id === 'credential' && skipCredential ? copy("Skip & continue") : copy("Save & continue")}
                </button>
              </div>
            </div>
          </form>
        )}
      </div>
    </dialog>
  )
}

function WizardEntryFields({ groups, builtinPlugins }: { groups: string[]; builtinPlugins?: BuiltinPluginInfo[] }) {
  const { copy } = useFormCopy()
  const dynamicAuth = authPlugins(builtinPlugins).map(mountActive)
  const dynamicObservers = observerPlugins(builtinPlugins).map(mountActive)
  const authOptions = dynamicAuth.length ? dynamicAuth : [...builtinAuthPlugins]
  const observerOptions = (dynamicObservers.length ? dynamicObservers : [...builtinObserverPlugins])
    .filter((item) => !isHostManagedMount(item))
  const [auth, setAuth] = useState('plugin')
  const [plugin, setPlugin] = useState<string>(authOptions[0])
  const ring = groups.find((group) => group === 'local') ?? groups.find((group) => group === 'default') ?? groups[0] ?? 'default'
  return (
    <>
      <label>
        {copy("Entry name")}
        <input name="name" required defaultValue="chat" />
      </label>
      <input type="hidden" name="releaseGroup" value={ring} />
      <input type="hidden" name="listener" value="data" />
      <input type="hidden" name="pathPrefix" value="/" />
      <input type="hidden" name="matchMode" value="by_model" />
      <input type="hidden" name="protocol" value="openai-chat@builtin" />
      <label className="sm:col-span-2">
        {copy("Host")}
        <input name="host" required defaultValue="*" placeholder={copy("* or chat.example.test")} />
      </label>
      <label className="sm:col-span-2">
        {copy("Caller authentication")}
        <select name="callerAuth" value={auth} onChange={(event) => setAuth(event.target.value)}>
          <option value="plugin">{copy("Require caller API key (public entry)")}</option>
          <option value="anonymous">{copy("Trusted ingress — anonymous callers")}</option>
        </select>
      </label>
      {auth === 'plugin' ? (
        <>
          <label className="sm:col-span-2">
            {copy("Authentication plugin")}
            <select name="authPlugin" value={plugin} onChange={(event) => setPlugin(event.target.value)}>
              {authOptions.map((item) => <option key={item} value={item}>{item}</option>)}
            </select>
          </label>
          <CallerAuthCreateFields plugin={plugin} />
        </>
      ) : null}
      <fieldset className="choice-card sm:col-span-2">
        <legend>{copy("Observers")}</legend>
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
        {copy("Fixed: listener data, protocol openai-chat@builtin, publish ring")} <code>{ring}</code>.
      </p>
    </>
  )
}
