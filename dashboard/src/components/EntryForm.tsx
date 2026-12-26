import { useFormCopy } from './formCopy'
import { useState, type FormEvent } from 'react'
import type { BuiltinPluginInfo, Entry, EntrySpec, PluginMount } from '../api/types'
import type { WorkspaceView } from './SideNav'
import {
  apiKeyRowsFromConfig, buildPrimaryAuth, emptyForwardDraft, emptyJwtDraft,
  forwardDraftFromConfig, isGlobalApiKeysConfig, jwtDraftFromConfig,
  type ApiKeyRow, type ForwardAuthDraft, type JwtDraft,
} from '../lib/authConfig'
import {
  buildObserverMounts,
  builtinAuthPlugins,
  builtinObserverPlugins,
  observerActives,
  unavailableAuthPlugins,
  withCurrent,
} from '../lib/catalog'
import { retainDraftOnConflict, type ConflictState } from '../lib/conflicts'
import { authPlugins, findPlugin, mountActive, observerPlugins, schemaForPlugin } from '../lib/pluginSchema'
import { isCrdSource } from '../lib/sources'
import { validateEntrySpec, type FieldError } from '../lib/validation'
import { CallerAuthEditor } from './CallerAuthFields'
import { isHostManagedMount } from './common/hostManaged'
import { SchemaConfigEditor } from './SchemaConfigEditor'
import { SourceBadge } from './SourceBadge'

/** Minimal route identity for the parent/child list inside the Entry editor. */
export interface EntryRouteSummary {
  namespace: string
  name: string
  entryId: string
  model?: string
  revision?: string
}

export interface EntryFormProps {
  entry: Entry
  builtinPlugins?: BuiltinPluginInfo[]
  onSave: (spec: EntrySpec, ifMatch: string) => Promise<Entry>
  disabled?: boolean
  /** Known release groups from Admin status; used for a simple select when present. */
  groups?: string[]
  /** Child routes of this entry (from the Admin snapshot). */
  routes?: EntryRouteSummary[]
  onAddRoute?: (entryId: string) => void
  onEditRoute?: (route: EntryRouteSummary) => void
  onOpenView?: (view: WorkspaceView) => void
}

const DEFAULT_LISTENER = 'data'
const DEFAULT_PROTOCOL = 'openai-chat@builtin'

type EntryWithAuthMode = Entry & { authMode?: 'public' | 'trusted' }

export function EntryForm({
  entry, builtinPlugins, onSave, disabled, groups = [], routes, onAddRoute, onEditRoute, onOpenView,
}: EntryFormProps) {
  const { copy } = useFormCopy()
  const savedWithMode = entry as EntryWithAuthMode
  const [draft, setDraft] = useState<EntrySpec>({
    ...entry.spec,
    listener: entry.spec.listener || DEFAULT_LISTENER,
    protocol: { ...entry.spec.protocol, active: entry.spec.protocol?.active || DEFAULT_PROTOCOL },
  })
  const [revision, setRevision] = useState(entry.meta.revision)
  const [errors, setErrors] = useState<FieldError[]>([])
  const [conflict, setConflict] = useState<ConflictState<EntrySpec> | null>(null)
  const [busy, setBusy] = useState(false)
  const [formError, setFormError] = useState<string | null>(null)
  const [saved, setSaved] = useState(false)
  const savedAuth = entry.spec.primaryAuth
  const [entryAuthMode, setEntryAuthMode] = useState<'public' | 'trusted'>(
    savedWithMode.authMode === 'trusted' || savedWithMode.authMode === 'public'
      ? savedWithMode.authMode
      : (savedAuth?.active ? 'public' : 'trusted'),
  )
  const [authMode, setAuthMode] = useState(savedAuth?.active ? 'plugin' : 'anonymous')
  const [authPlugin, setAuthPlugin] = useState(savedAuth?.active || builtinAuthPlugins[0])
  const [authDirty, setAuthDirty] = useState(false)
  const [keyRows, setKeyRows] = useState<ApiKeyRow[]>(() => initialKeyRows(entry))
  const [useGlobalKeys, setUseGlobalKeys] = useState<boolean>(() => {
    if (savedAuth?.active === 'api-key@builtin') {
      if (isGlobalApiKeysConfig(savedAuth.config)) return true
      return initialKeyRows(entry).every((row) => !row.id && !row.subject)
    }
    return true
  })
  const [jwt, setJwt] = useState<JwtDraft>(() => savedAuth?.active === 'jwt@builtin' ? jwtDraftFromConfig(savedAuth.config) : emptyJwtDraft())
  const [forward, setForward] = useState<ForwardAuthDraft>(() => (
    savedAuth?.active === 'forward-auth@builtin' ? forwardDraftFromConfig(savedAuth.config) : emptyForwardDraft()
  ))
  const groupOptions = groups.length ? groups : [draft.releaseGroup].filter(Boolean)
  // Catalog-driven options; the small legacy list is only a fallback when an
  // older Admin returns no plugin catalog at all.
  const dynamicAuth = authPlugins(builtinPlugins).map(mountActive)
  const dynamicObservers = observerPlugins(builtinPlugins).map(mountActive)
  const authOptions = withPlugin(builtinPlugins ? dynamicAuth : [...builtinAuthPlugins], savedAuth?.active)
  const [observers, setObservers] = useState<string[]>(() => observerActives(entry.spec.observerPlugins))
  const observerOptions = withCurrent(builtinPlugins ? dynamicObservers : [...builtinObserverPlugins], observers)
    .filter((item) => !isHostManagedMount(item))
  const readOnlySource = isCrdSource(entry.meta.source)
  const duplicateObserver = new Set(observers).size !== observers.length
  const locked = disabled || busy || readOnlySource || duplicateObserver
  const childRoutes = (routes ?? []).filter((route) =>
    route.entryId === entry.meta.name && route.namespace === entry.meta.namespace,
  )

  function update<K extends keyof EntrySpec>(key: K, value: EntrySpec[K]) {
    setDraft((prev) => ({ ...prev, [key]: value }))
    setSaved(false)
  }

  function observerMount(active: string): PluginMount {
    return draft.observerPlugins?.find((mount) => mount.active === active) ?? { active }
  }

  function patchObserverMount(active: string, mount: PluginMount) {
    setDraft((prev) => {
      const rest = (prev.observerPlugins ?? []).filter((item) => item.active !== active)
      return { ...prev, observerPlugins: [...rest, mount] }
    })
    setSaved(false)
  }

  async function handleSubmit(e: FormEvent) {
    e.preventDefault()
    if (locked) return
    const activeAuthMode = entryAuthMode === 'public' && authMode === 'anonymous' ? 'plugin' : authMode
    const auth = resolvePrimaryAuth(activeAuthMode, authPlugin, authDirty, draft.primaryAuth, { keyRows, useGlobalKeys, jwt, forward })
    if (auth.error) {
      setFormError(auth.error)
      return
    }
    if (entryAuthMode === 'public' && !auth.mount) {
      setFormError(copy("A public entry requires a primary authentication plugin."))
      return
    }
    const next: EntrySpec = {
      ...draft,
      listener: draft.listener.trim() || DEFAULT_LISTENER,
      protocol: { ...draft.protocol, active: draft.protocol?.active || DEFAULT_PROTOCOL },
      primaryAuth: auth.mount,
      observerPlugins: buildObserverMounts(observers, draft.observerPlugins),
      authMode: entryAuthMode,
    } as EntrySpec
    const fieldErrors = validateEntrySpec(next)
    setErrors(fieldErrors)
    if (fieldErrors.length) return
    setBusy(true)
    setFormError(null)
    try {
      const savedEntry = await onSave(next, revision)
      const savedMode = (savedEntry as EntryWithAuthMode).authMode
      setRevision(savedEntry.meta.revision)
      setDraft({
        ...savedEntry.spec,
        listener: savedEntry.spec.listener || DEFAULT_LISTENER,
        protocol: { ...savedEntry.spec.protocol, active: savedEntry.spec.protocol?.active || DEFAULT_PROTOCOL },
      })
      if (savedMode === 'public' || savedMode === 'trusted') setEntryAuthMode(savedMode)
      setKeyRows(initialKeyRows(savedEntry))
      setObservers(observerActives(savedEntry.spec.observerPlugins))
      setAuthDirty(false)
      setConflict(null)
      setSaved(true)
    } catch (err) {
      const kept = retainDraftOnConflict(next, err, revision)
      if (kept) {
        setConflict(kept)
        setFormError(kept.message)
      } else {
        setFormError(err instanceof Error ? err.message : copy("save failed"))
      }
    } finally {
      setBusy(false)
    }
  }

  return (
    <form className="stack" onSubmit={handleSubmit} aria-busy={busy} data-testid="entry-form">
      <div className="mb-1">
        <div className="flex flex-wrap items-center gap-2">
          <h3 className="wrap-anywhere">{entry.meta.name}</h3>
          <SourceBadge source={entry.meta.source} />
        </div>
        <p className="muted mt-1 text-xs">
          {copy("Entry ·")} {entry.meta.namespace} · <code data-testid="entry-revision">{revision}</code>
        </p>
      </div>
      {duplicateObserver && <p role="alert">{copy("Read-only. Multiple observer mounts share the same plugin.")}</p>}
      {readOnlySource ? (
        <p className="warn" role="status" data-testid="crd-readonly-warning">
          {copy("This resource is managed by a Kubernetes CRD (source.kind = crd). It is read-only here; change the CRD source for lasting edits.")}
        </p>
      ) : null}

      <EntryRoutesSection
        routes={childRoutes}
        onAddRoute={onAddRoute ? () => onAddRoute(entry.meta.name) : undefined}
        onEditRoute={onEditRoute}
        onOpenView={onOpenView}
      />

      <div className="stack">
        <label>
          {copy("Host")}
          <input
            value={draft.host}
            disabled={locked}
            onChange={(ev) => update('host', ev.target.value)}
            data-testid="field-host"
            placeholder={copy("* or api.example.test")}
          />
        </label>
        <p className="hint">
          {copy("Exact host,")} <code>*.example.test</code>{copy(", or")} <code>*</code> {copy("for any Host header. A literal")} <code>127.0.0.1</code> {copy("will not match requests to the machine IP.")}
        </p>
      </div>
      <label>
        {copy("Path prefix")}
        <input
          value={draft.pathPrefix}
          disabled={locked}
          onChange={(ev) => update('pathPrefix', ev.target.value)}
          data-testid="field-pathPrefix"
        />
      </label>
      <label>
        {copy("Match by")}
        <select
          value={draft.matchMode}
          disabled={locked}
          onChange={(ev) => update('matchMode', ev.target.value)}
          data-testid="field-matchMode"
        >
          <option value="by_model">{copy("Model name in the request")}</option>
          <option value="by_path">{copy("URL path")}</option>
          <option value="passthrough">{copy("Path passthrough")}</option>
        </select>
      </label>
      <label>
        {copy("Entry access mode")}
        <select
          value={entryAuthMode}
          disabled={locked}
          onChange={(ev) => {
            const next = ev.target.value === 'trusted' ? 'trusted' : 'public'
            setEntryAuthMode(next)
            if (next === 'public' && authMode === 'anonymous') setAuthMode('plugin')
            setSaved(false)
          }}
          data-testid="field-entry-auth-mode"
        >
          <option value="public">{copy("Public — primary authentication required")}</option>
          <option value="trusted">{copy("Trusted ingress — anonymous callers allowed")}</option>
        </select>
        <span className="muted text-xs">{copy("Trust is declared here, never inferred from the request Host.")}</span>
      </label>
      <label>
        {copy("Caller authentication")}
        <select
          value={authMode}
          disabled={locked}
          onChange={(ev) => {
            setAuthMode(ev.target.value)
            setAuthDirty(true)
            setSaved(false)
          }}
          data-testid="field-caller-auth"
        >
          <option value="anonymous" disabled={entryAuthMode === 'public'}>{copy("No authentication (trusted ingress only)")}</option>
          <option value="plugin">{copy("Authentication plugin")}</option>
        </select>
        {entryAuthMode === 'public' ? (
          <span className="muted text-xs" data-testid="public-anonymous-disabled">
            {copy("A public entry requires primary authentication; anonymous callers are disabled.")}
          </span>
        ) : null}
      </label>
      {authMode === 'plugin' && (unavailableAuthPlugins as readonly string[]).includes(authPlugin) ? (
        <p className="warn text-xs" role="status">
          <code>{authPlugin}</code> {copy("is retained for migration but is not publishable on the formal request path. Switch to")} <code>api-key@builtin</code> {copy("before the next preview/publish.")}
        </p>
      ) : null}
      {authMode === 'plugin' ? (
        <label>
          {copy("Authentication plugin")}
          <select
            value={authPlugin}
            disabled={locked}
            onChange={(ev) => {
              setAuthPlugin(ev.target.value)
              setAuthDirty(true)
              setSaved(false)
            }}
            data-testid="field-auth-plugin"
          >
            {authOptions.map((plugin) => (
              <option key={plugin} value={plugin}>
                {(unavailableAuthPlugins as readonly string[]).includes(plugin)
                  ? copy("{0} (unsupported — migrate)", plugin)
                  : plugin}
              </option>
            ))}
          </select>
        </label>
      ) : null}
      {authMode === 'plugin' ? (
        <CallerAuthEditor
          plugin={authPlugin}
          rows={keyRows}
          useGlobalKeys={useGlobalKeys}
          onUseGlobalKeys={(next) => { setAuthDirty(true); setSaved(false); setUseGlobalKeys(next) }}
          onRows={(next) => { setAuthDirty(true); setSaved(false); setKeyRows(next) }}
          jwt={jwt}
          onJwt={(next) => { setAuthDirty(true); setSaved(false); setJwt(next) }}
          forward={forward}
          onForward={(next) => { setAuthDirty(true); setSaved(false); setForward(next) }}
          disabled={locked}
        />
      ) : null}
      {authMode === 'plugin' && schemaForPlugin(builtinPlugins, authPlugin) ? (
        <div className="rounded-lg border border-slate-200 p-3" data-testid="auth-schema-config">
          <p className="muted mb-2 text-xs"><code>{authPlugin}</code> {copy("configuration")}</p>
          <SchemaConfigEditor
            schema={schemaForPlugin(builtinPlugins, authPlugin)}
            mount={draft.primaryAuth?.active === authPlugin ? draft.primaryAuth : { active: authPlugin }}
            disabled={locked}
            onChange={(next) => update('primaryAuth', next)}
          />
        </div>
      ) : null}

      {groupOptions.length > 1 ? (
        <label>
          {copy("Publish ring")}
          <select
            value={draft.releaseGroup}
            disabled={locked}
            onChange={(ev) => update('releaseGroup', ev.target.value)}
            data-testid="field-releaseGroup"
          >
            {groupOptions.map((group) => (
              <option key={group} value={group}>{group}</option>
            ))}
          </select>
          <span className="muted text-xs">{copy("Which data-plane ring gets this entry when you publish.")}</span>
        </label>
      ) : (
        <>
          <input type="hidden" name="releaseGroup" value={draft.releaseGroup} data-testid="field-releaseGroup" readOnly />
          <p className="muted text-xs">
            {copy("Publish ring")} <code>{draft.releaseGroup || 'default'}</code> {copy("· listener")} <code>{draft.listener || DEFAULT_LISTENER}</code> {copy("· protocol")}{' '}
            <code>{draft.protocol.active || DEFAULT_PROTOCOL}</code>. Saving keeps these stored values. New entries use listener <code>{DEFAULT_LISTENER}</code>.
          </p>
        </>
      )}

      {groupOptions.length > 1 ? (
        <p className="muted text-xs">
          {copy("Listener")} <code>{draft.listener || DEFAULT_LISTENER}</code> {copy("and protocol")} <code>{draft.protocol.active || DEFAULT_PROTOCOL}</code> {copy("stay as stored. The local data plane matches listener")} <code>{DEFAULT_LISTENER}</code>.
        </p>
      ) : null}

      <fieldset className="choice-card" data-testid="field-observers">
        <legend>{copy("Observers")}</legend>
        <p className="hint">
          {copy("Async access logs / metrics selected from the live Admin catalog (publishable Observer / ConsumeEvents only).")}
          <code>telemetry@builtin</code> {copy("is host-managed and never appears in a publish list.")}
        </p>
        <div className="stack gap-2">
          {observerOptions.map((plugin) => {
            const checked = observers.includes(plugin)
            return (
              <label key={plugin} className="choice">
                <input
                  type="checkbox"
                  checked={checked}
                  disabled={locked || !schemaForPlugin(builtinPlugins, plugin) || !dynamicObservers.includes(plugin)}
                  data-testid={`observer-${plugin}`}
                  onChange={(event) => {
                    setObservers((prev) => (
                      event.target.checked
                        ? [...prev, plugin]
                        : prev.filter((item) => item !== plugin)
                    ))
                    setSaved(false)
                  }}
                />
                <span><code>{plugin}</code></span>
              </label>
            )
          })}
        </div>
        {observers.map((plugin) => {
          const schema = schemaForPlugin(builtinPlugins, plugin)
          const known = Boolean(findPlugin(builtinPlugins, plugin))
          if (!schema || !known || !dynamicObservers.includes(plugin)) return null
          return (
            <div key={`${plugin}-config`} className="mt-2 rounded-lg border border-slate-200 p-3" data-testid={`observer-config-${plugin}`}>
              <p className="muted mb-2 text-xs"><code>{plugin}</code> {copy("configuration")}</p>
              <SchemaConfigEditor
                schema={schema}
                mount={observerMount(plugin)}
                disabled={locked}
                onChange={(next) => patchObserverMount(plugin, next)}
              />
            </div>
          )
        })}
      </fieldset>

      {errors.map((err) => (
        <p key={err.field} className="error" role="alert" data-testid="validation-error">
          {err.field}: {err.message}
        </p>
      ))}
      {conflict ? (
        <p className="warn" role="alert" data-testid="conflict-banner">
          {copy("Version conflict (")}{conflict.code}{copy("). Your input was kept; refresh intentionally if you want the server copy. Server revision hint:")} {conflict.serverRevision ?? copy("unknown")}.
        </p>
      ) : null}
      {formError && !conflict ? (
        <p className="error" role="alert">
          {formError}
        </p>
      ) : null}
      {saved ? <p className="ok" role="status">{copy("Draft saved. Publish a release to apply the change.")}</p> : null}
      <div className="border-t border-slate-200 pt-3">
        <button type="submit" className="btn btn-primary" disabled={locked}>
          {busy ? copy("Saving…") : copy("Save draft")}
        </button>
      </div>
    </form>
  )
}

function initialKeyRows(entry: Entry): ApiKeyRow[] {
  if (Array.isArray(entry.callerKeys) && entry.callerKeys.length > 0) {
    return entry.callerKeys.map((item) => ({
      id: item.id,
      secret: '',
      subject: item.subject,
      ...(item.attrs ? { attrs: item.attrs } : {}),
      ...(item.allowedModels !== undefined ? { allowedModels: item.allowedModels } : {}),
    }))
  }
  const auth = entry.spec.primaryAuth
  const rows = auth?.active === 'api-key@builtin' ? apiKeyRowsFromConfig(auth.config) : []
  return rows.length ? rows : (isGlobalApiKeysConfig(auth?.config) ? [] : [{ secret: '', subject: '' }])
}

function resolvePrimaryAuth(
  mode: string,
  plugin: string,
  dirty: boolean,
  current: PluginMount | undefined,
  drafts: { keyRows: ApiKeyRow[]; useGlobalKeys: boolean; jwt: JwtDraft; forward: ForwardAuthDraft },
): { mount?: PluginMount; error?: string } {
  if (mode !== 'plugin') return {}
  if (!dirty && current?.active === plugin) return { mount: current }
  return buildPrimaryAuth({
    plugin,
    useGlobalKeys: drafts.useGlobalKeys,
    apiKeys: drafts.keyRows,
    jwt: drafts.jwt,
    forward: drafts.forward,
  }, current)
}

function withPlugin(plugins: readonly string[], current?: string): string[] {
  if (!current || plugins.includes(current)) return [...plugins]
  return [current, ...plugins]
}

/** Child model routes are declared under /entries/{id}/routes/{key}. */
function EntryRoutesSection({
  routes, onAddRoute, onEditRoute, onOpenView,
}: {
  routes: EntryRouteSummary[]
  onAddRoute?: () => void
  onEditRoute?: (route: EntryRouteSummary) => void
  onOpenView?: (view: WorkspaceView) => void
}) {
  const { copy } = useFormCopy()
  if (!routes.length && !onAddRoute) return null
  return (
    <fieldset className="choice-card" data-testid="entry-routes">
      <legend>{copy("Model routes under this entry")}</legend>
      <p className="hint">
        <span className="badge badge-neutral" data-testid="entry-route-count">{routes.length}</span>{' '}
        {routes.length === 1 ? copy('route') : copy('routes')} {copy("declared under this entry. Each route is a draft until published.")}
      </p>
      {routes.length ? (
        <ul className="stack gap-1">
          {routes.map((route) => (
            <li key={`${route.namespace}/${route.name}`} className="flex flex-wrap items-center gap-2 text-xs">
              <code className="wrap-anywhere">{route.model ?? route.name}</code>
              {route.revision ? <span className="muted font-mono">{route.revision}</span> : null}
              {onEditRoute ? (
                <button type="button" className="btn py-1" data-testid={`entry-route-edit-${route.name}`} onClick={() => onEditRoute(route)}>{copy("Edit route")}</button>
              ) : null}
            </li>
          ))}
        </ul>
      ) : null}
      <div className="flex flex-wrap gap-2">
        {onAddRoute ? (
          <button type="button" className="btn" data-testid="entry-add-route" onClick={onAddRoute}>{copy("Add route")}</button>
        ) : null}
        {onOpenView ? (
          <button type="button" className="btn btn-secondary" data-testid="entry-view-routes" onClick={() => onOpenView('route')}>{copy("View model routes")}</button>
        ) : null}
      </div>
    </fieldset>
  )
}
