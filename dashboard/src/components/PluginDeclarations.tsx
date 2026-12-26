import { useState } from 'react'
import { AdminAPIError, type AdminClient } from '../api/client'
import { pluginMetadata } from './plugins/pluginMetadata'
import { ErrorCodes, type BuiltinPluginInfo, type PluginImpact, type PluginVersion } from '../api/types'
import { queryFailure } from '../lib/availability'
import { formatCanonicalHashRoute } from '../lib/hashRoute'
import { useI18n } from '../i18n'
import { issueText } from '../i18n/observationIssues'
import { usePluginCopy } from './plugins/pluginCopy'
import { mountView } from './plugins/pluginMountView'
import { approvedSchema, pluginState, pluginKey } from '../lib/pluginSchema'

type Props = {
  client: AdminClient
  versions: PluginVersion[]
  catalog: BuiltinPluginInfo[]
  selected?: BuiltinPluginInfo
  namespaces?: string[]
  groups?: string[]
  currentNamespace?: string
  previewReady?: boolean
  canMount?: (plugin: BuiltinPluginInfo) => boolean
  refresh: () => Promise<void>
}

function only(values: string[]) {
  const options = [...new Set(values.filter(Boolean))]
  return options.length === 1 ? options[0] : ''
}

export function PluginDeclarations({ client, versions, catalog, refresh, selected, namespaces = [], groups = [],
  currentNamespace, previewReady, canMount }: Props) {
  const t = usePluginCopy()
  const { locale } = useI18n()
  const available = catalog.filter(item => item.runtime === 'grpc' && pluginState(item) === 'Publishable')
  const defaults = {
    namespace: currentNamespace && client.canReadScoped('plugins.read', currentNamespace) ? currentNamespace : only(namespaces),
    name: selected?.name ?? '', version: selected?.version ?? '', releaseGroup: only(groups),
  }
  const [selection, setIdentity] = useState<typeof defaults>()
  const identity = selection ?? defaults
  const { namespace, name, version, releaseGroup } = identity
  const [saved, setSaved] = useState<PluginVersion>()
  const [draft, setDraft] = useState<PluginVersion['spec']>()
  const [impact, setImpact] = useState<PluginImpact>()
  const [note, setNote] = useState('')
  const [busy, setBusy] = useState(false)
  const [checked, setChecked] = useState<string>()
  const [conflict, setConflict] = useState(false)
  const canRead = client.can('plugins.read', namespace, releaseGroup)
  const editable = !conflict && (!saved || ['admin', 'api'].includes(saved.meta.source?.kind))
  const canWrite = editable && client.can('plugins.write', namespace, releaseGroup)
  const key = name + '@' + version
  const matches = catalog.filter(row => row.key === key || (row.name === name && row.version === version))
  const item = matches.length === 1 && matches[0].key === key && matches[0].name === name &&
    matches[0].version === version ? matches[0] : undefined
  const eligible = item?.runtime === 'grpc' && pluginState(item) === 'Publishable' ? item : undefined
  const candidate = approvedSchema(eligible) ? eligible : undefined
  const listed = versions.find(row => row.meta.namespace === namespace && row.meta.name === name && row.spec?.version === version)
  const owned = saved ?? listed
  const externalOwner = owned && !['admin', 'api'].includes(owned.meta.source?.kind)
  const score = eligible?.category === 'l2' && eligible.stages?.includes('Score')
  const metadata = eligible && pluginMetadata(eligible)
  const checkKey = JSON.stringify([identity, metadata, eligible?.schemaStatus])
  const canCreate = metadata && canWrite && !owned && checked === checkKey
  const valid = Object.values(identity).every(value => /^[A-Za-z0-9_][A-Za-z0-9_.-]*$/.test(value))

  function reset(next: typeof identity) {
    setChecked(undefined)
    setIdentity(next)
    setSaved(undefined)
    setDraft(undefined)
    setImpact(undefined)
    setConflict(false)
    setNote('')
  }

  async function run(action: 'create' | 'load' | 'save' | 'delete') {
    if (busy || !valid || !canRead) return
    if (action === 'create' && (!canCreate || !window.confirm(
      [t.confirmCreate, namespace + '/' + key, t.releaseGroup + ' · ' + releaseGroup,
        t.implementation + ' · ' + metadata.implementationId, t.stages + ' · ' + metadata.stages.join(', ')].join('\n')
    ))) return
    if (action === 'save' && (!candidate || !canWrite || !draft || (!saved && listed))) return
    if (action === 'delete' && (!saved || !candidate || !editable || impact?.inUse !== false ||
      !client.can('plugins.delete', namespace, releaseGroup))) return
    setIdentity(identity)
    setChecked(undefined)
    setBusy(true)
    setNote('')
    setImpact(undefined)
    try {
      if (action === 'delete' && saved) {
        await client.deletePluginVersion(namespace, name, version, saved.meta.revision, releaseGroup)
        reset(identity)
        setNote(t.deleted)
        await refresh()
        return
      }
      if (action === 'save' && draft) {
        await client.putPluginVersion(namespace, name, draft, saved?.meta.revision, releaseGroup)
        await refresh()
      }
      const current = action === 'create' && metadata
        ? await client.putPluginVersion(namespace, name, { version, ...metadata }, undefined, releaseGroup)
        : await client.getPluginVersion(namespace, name, version, releaseGroup)
      if (current.meta.namespace !== namespace || current.meta.name !== name || current.spec.version !== version || !current.meta.revision) throw Error(t.failure)
      setSaved(current)
      setDraft(current.spec)
      setConflict(false)
      if (action === 'create') {
        setNote(t.created)
        try {
          await refresh()
        } catch {
          setNote(t.created + ' ' + t.refresh)
        }
        return
      }
      if (client.can('releases.read', namespace, releaseGroup)) {
        try {
          setImpact(await client.pluginImpact(namespace, name, version, releaseGroup))
        } catch (error) {
          setNote(queryFailure(error))
          return
        }
      } else {
        setNote(t.impactDenied)
      }
      if (action === 'save' && client.can('releases.read', namespace, releaseGroup)) setNote(t.saved)
    } catch (err) {
      setSaved(undefined)
      setDraft(undefined)
      if (err instanceof AdminAPIError && [409, 412].includes(err.status)) {
        setConflict(true)
        setNote(t.conflict)
      } else if (action === 'load' && err instanceof AdminAPIError && err.status === 404 && err.code === ErrorCodes.NotFound) {
        setConflict(false)
        if (metadata && !owned && canWrite) setChecked(checkKey)
        setNote(t.notFound)
      } else setNote(queryFailure(err))
    } finally { setBusy(false) }
  }

  if (!client.canReadScoped('plugins.read')) return <p role="status">{t.denied}</p>
  return <section className="panel panel-body stack gap-3 min-w-0 [overflow-wrap:anywhere]">
    <div className="flex flex-wrap items-center justify-between gap-2">
      <h2>{t.title}</h2>
      <a className="resource-link" href={formatCanonicalHashRoute({ view: 'plugins' })}>{t.back}</a>
    </div>
    <fieldset disabled={busy} className="stack gap-2 min-w-0">
      <label>{t.choose}
        <select className="max-w-full" value={eligible ? pluginKey(eligible) : ''} onChange={event => {
          const next = available.find(row => pluginKey(row) === event.target.value)
          reset({ ...identity, name: next?.name ?? '', version: next?.version ?? '' })
        }}>
          <option value="">—</option>
          {available.map((row, i) => <option key={i}>{pluginKey(row)}</option>)}
        </select>
      </label>
      <div className="flex flex-wrap gap-2">{versions.map(({ meta, spec }) =>
        client.canReadScoped('plugins.read', meta.namespace, releaseGroup) && spec?.version &&
        <button className="btn" key={meta.namespace + '/' + meta.name + '@' + spec.version}
          onClick={() => reset({ namespace: meta.namespace, name: meta.name, version: spec.version, releaseGroup })}>
          {meta.namespace}/{meta.name}@{spec.version}</button>)}</div>
      <datalist id="plugin-namespace">{[...new Set(namespaces)].map(value => <option key={value} value={value} />)}</datalist>
      <datalist id="plugin-releaseGroup">{[...new Set(groups)].map(value => <option key={value} value={value} />)}</datalist>
      <div className="grid grid-cols-2 gap-3 lg:grid-cols-4">
        {(Object.keys(identity) as Array<keyof typeof identity>).map(key =>
          <label className="min-w-0" key={key}>{t[key]}<input className="input max-w-full"
            list={key === 'namespace' || key === 'releaseGroup' ? 'plugin-' + key : undefined}
            value={identity[key]} required pattern="[A-Za-z0-9_][A-Za-z0-9_.\-]*"
            onChange={event => reset({ ...identity, [key]: event.target.value.trim() })} /></label>)}
      </div>
      {!valid && <p>{t.scope}</p>}
      {!namespace && client.canReadScoped('plugins.read', 'default', releaseGroup) &&
        <button className="btn" onClick={() => reset({ ...identity, namespace: 'default' })}>{t.useDefault}</button>}
      {!releaseGroup && <p>{t.groupHint} {[...new Set(groups)].join(', ')}</p>}
      {valid && !canRead && <p>{t.denied}</p>}
      {valid && canRead && <>
        <dl aria-label={t.summary} className="grid grid-cols-2 gap-3 rounded-xl border border-line bg-surface-muted p-3 sm:grid-cols-4">
          {[
            [t.presence, item ? t.found : t.unavailableVersion],
            [t.declaration, saved ? t.exists : listed ? t.found : canCreate ? t.absentDraft : t.uncheckedDraft],
            [t.references, !impact ? t.pending : impact.inUse === true ? t.used : impact.inUse === false ? t.unused : t.pending],
            [t.runtimeCheck, t.checkRuntime],
          ].map(([label, value]) => <div key={label}>
            <dt className="muted text-xs">{label}</dt>
            <dd className="mt-1 font-semibold">{value}</dd>
          </div>)}
        </dl>
        {(!item || !eligible || (listed && !saved)) &&
          <p>{!item ? t.absent : !eligible ? t.blocked : t.listed}</p>}
        {externalOwner && <p>{owned.meta.source?.kind} · {t.owner}</p>}
        {!externalOwner && !client.can('plugins.write', namespace, releaseGroup) && <p>{t.write}</p>}
        {item && !candidate && !metadata && <p>{t.locked} Schema {item.schemaStatus ?? t.unknown} · {t.policy} {item.sensitivePolicy ?? t.unknown}</p>}
        {eligible?.runtime === 'grpc' && !metadata && !candidate && <p>{t.unsupported}</p>}
        {metadata && canWrite && !owned && <div className="stack gap-2">
          <p className="hint">{t.metadataOnly} {!canCreate && t.example}</p>
          <div className="flex flex-wrap gap-x-4 gap-y-1">
            <span>{t.implementation} · <code>{metadata.implementationId}</code></span>
            <span>{t.stages} · <code>{metadata.stages.join(', ')}</code></span>
          </div>
          <details>
            <summary className="resource-link cursor-pointer">{t.technical}</summary>
            <code>PUT /admin/v1/namespaces/{namespace}/plugins/{name}/versions/{version}</code>
            <textarea readOnly aria-label="PluginVersion JSON" rows={9} className="w-full font-mono text-sm"
              value={JSON.stringify({ version, ...metadata }, null, 2)} onFocus={event => event.target.select()} />
          </details>
        </div>}
      </>}
      {valid && canRead && <div className="flex flex-wrap gap-2">
        <button className={canCreate || saved ? 'btn' : 'btn btn-primary'} onClick={() => void run('load')}>{conflict ? t.reload : t.load}</button>
        {canCreate && <button className="btn btn-primary" onClick={() => void run('create')}>{t.register}</button>}
        {candidate && canWrite && !owned && !draft && <button className="btn" onClick={() => setDraft({
          version, carrier: candidate.runtime, category: candidate.category, stages: candidate.stages ?? [],
          implementationId: candidate.implementationId ?? '', carrierProtocol: candidate.carrierProtocol,
        })}>{t.create}</button>}
      </div>}
      <p role="status" className={note ? 'banner' : 'sr-only'}>{issueText(note, locale)}</p>
      {draft && canRead && <>
        <p>{t.revision} {saved?.meta.revision ?? t.fresh} · {saved?.meta.source?.kind ?? 'api'} · {draft.category} · {draft.carrier} · {draft.stages?.join(', ')}</p>
        {candidate && canWrite ? <form className="stack gap-2" onSubmit={event => { event.preventDefault(); void run('save') }}>
          <label>{t.implementation}<input className="input" required pattern="[A-Za-z0-9_.:/\-]+" value={draft.implementationId ?? ''}
            onChange={event => setDraft({ ...draft, implementationId: event.target.value })} /></label>
          <label>{t.permissions}<input className="input" value={draft.permissions?.join(',') ?? ''}
            onChange={event => setDraft({ ...draft, permissions: event.target.value ? event.target.value.split(',') : [] })} /></label>
          <button className="btn" disabled={Boolean(!saved && listed) || draft === saved?.spec || Boolean(draft.permissions?.some(value => !value.trim()))}>{t.save}</button>
          <button type="button" className="btn" onClick={() => setDraft(saved?.spec)}>{t.discard}</button>
        </form> : null}
        {impact && <>
          <p>{t.baseline} {impact.baseline ?? t.unknown}</p>
          <ul>{impact.items?.map((item, i) => <li key={i}>{item.kind} {item.name}{item.name.endsWith('@' + item.version) ? '' : '@' + item.version} · {item.path} · {item.change}</li>)}</ul>
          {saved && candidate && editable && impact.inUse === false && client.can('plugins.delete', namespace, releaseGroup) &&
            <button className="btn" onClick={() => { if (window.confirm(t.confirm)) void run('delete') }}>{t.remove}</button>}
        </>}
      </>}
      {valid && canRead && eligible && <ol className="grid gap-3 border-t border-line pt-4 sm:grid-cols-2">
        <li className="stack gap-2"><h3>{t.configure}</h3><p className="muted">{t.path}</p><code>{name}@{version} · {score ? t.score : eligible.stages?.join(', ')}</code>{' '}
          {canMount?.(eligible) ? <a className="btn" href={formatCanonicalHashRoute({ view: mountView(eligible) })}>{t.mount}</a> : t.ask}</li>
        <li className="stack gap-2"><h3>{t.rollout}</h3><p className="muted">{t.check}</p> {previewReady && client.can('releases.preview') ?
          <a className="btn" href={formatCanonicalHashRoute({ view: 'publish' })}>{t.preview}</a> : t.ask}</li>
      </ol>}
      {valid && canRead && <div className="flex flex-wrap gap-2">
        {client.can('releases.read', namespace, releaseGroup) && <a className="btn" href={formatCanonicalHashRoute({ view: 'releases', releaseGroup })}>{t.history}</a>}
        {client.canReadScoped('status.read', namespace, releaseGroup) && <a className="btn" href={formatCanonicalHashRoute({ view: 'overview', releaseGroup })}>{t.verify}</a>}
      </div>}
    </fieldset>
  </section>
}
