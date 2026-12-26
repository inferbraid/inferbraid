import { useState } from 'react'
import { AdminAPIError, type AdminClient } from '../api/client'
import type { BuiltinPluginInfo, PluginImpact, PluginVersion } from '../api/types'
import { queryFailure } from '../lib/availability'
import { formatCanonicalHashRoute } from '../lib/hashRoute'
import { approvedSchema } from '../lib/pluginSchema'

type Props = {
  client: AdminClient
  versions: PluginVersion[]
  catalog: BuiltinPluginInfo[]
  refresh: () => Promise<void>
}

export function PluginDeclarations({ client, versions, catalog, refresh }: Props) {
  const [identity, setIdentity] = useState({ namespace: '', name: '', version: '', releaseGroup: '' })
  const { namespace, name, version, releaseGroup } = identity
  const [saved, setSaved] = useState<PluginVersion>()
  const [draft, setDraft] = useState<PluginVersion['spec']>()
  const [impact, setImpact] = useState<PluginImpact>()
  const [note, setNote] = useState('')
  const [busy, setBusy] = useState(false)
  const [conflict, setConflict] = useState(false)
  const canRead = client.can('plugins.read', namespace, releaseGroup)
  const editable = !conflict && (!saved || ['admin', 'api'].includes(saved.meta.source?.kind))
  const canWrite = editable && client.can('plugins.write', namespace, releaseGroup)
  const candidate = catalog.find(item => item.name === name && item.version === version && item.publishable && approvedSchema(item))
  const valid = Object.values(identity).every(value => /^[A-Za-z0-9_][A-Za-z0-9_.-]*$/.test(value))

  function reset(next: typeof identity) {
    setIdentity(next)
    setSaved(undefined)
    setDraft(undefined)
    setImpact(undefined)
    setConflict(false)
    setNote('')
  }

  async function run(action: 'load' | 'save' | 'delete') {
    if (busy || !valid || !canRead) return
    setBusy(true)
    setNote('')
    setImpact(undefined)
    try {
      if (action === 'delete' && saved) {
        await client.deletePluginVersion(namespace, name, version, saved.meta.revision, releaseGroup)
        reset(identity)
        setNote('Draft deleted. Active releases are unchanged.')
        await refresh()
        return
      }
      if (action === 'save' && draft) {
        await client.putPluginVersion(namespace, name, draft, saved?.meta.revision, releaseGroup)
        await refresh()
      }
      const current = await client.getPluginVersion(namespace, name, version, releaseGroup)
      if (current.meta.namespace !== namespace || current.meta.name !== name || current.spec.version !== version || !current.meta.revision) throw Error('Invalid declaration')
      setSaved(current)
      setDraft(current.spec)
      setConflict(false)
      if (client.can('releases.read', namespace, releaseGroup)) {
        setImpact(await client.pluginImpact(namespace, name, version, releaseGroup))
      } else {
        setNote('Impact requires permission to read the release and its dependencies.')
      }
      if (action === 'save' && client.can('releases.read', namespace, releaseGroup)) setNote('Draft saved. Ask an authorized publisher to review the preview.')
    } catch (err) {
      setSaved(undefined)
      setDraft(undefined)
      if (err instanceof AdminAPIError && [409, 412].includes(err.status)) {
        setConflict(true)
        setNote('Conflict. Reload and review the current declaration and dependencies.')
      } else setNote(queryFailure(err))
    } finally { setBusy(false) }
  }

  return <section className="panel panel-body stack gap-3">
    <h2>Plugin version declarations</h2>
    <p>Catalog entries describe local capabilities. Preparation and installation are unknown without release evidence.</p>
    <fieldset disabled={busy} className="stack gap-2">
      <div className="flex flex-wrap gap-2">{versions.map(({ meta, spec }) =>
        client.canReadScoped('plugins.read', meta.namespace, releaseGroup) && spec?.version &&
        <button className="btn" key={meta.namespace + '/' + meta.name + '@' + spec.version}
          onClick={() => reset({ namespace: meta.namespace, name: meta.name, version: spec.version, releaseGroup })}>
          {meta.namespace}/{meta.name}@{spec.version}</button>)}</div>
      <div className="flex flex-wrap gap-2">
        {(Object.keys(identity) as Array<keyof typeof identity>).map(key =>
          <label key={key}>{key}<input className="input" value={identity[key]} required pattern="[A-Za-z0-9_][A-Za-z0-9_.\-]*"
            onChange={event => reset({ ...identity, [key]: event.target.value.trim() })} /></label>)}
      </div>
      {valid && !canRead && <p>Request permission for this scope.</p>}
      {valid && canRead && <div className="flex gap-2">
        <button className="btn" onClick={() => void run('load')}>{conflict ? 'Reload and review' : 'Load declaration and impact'}</button>
        {candidate && canWrite && !saved && !draft && <button className="btn" onClick={() => setDraft({
          version, carrier: candidate.runtime, category: candidate.category, stages: candidate.stages ?? [],
          implementationId: candidate.implementationId ?? '', carrierProtocol: candidate.carrierProtocol,
        })}>New declaration</button>}
      </div>}
      {draft && canRead && <>
        <p>Revision {saved?.meta.revision ?? 'new'} · {saved?.meta.source?.kind ?? 'api'} · {draft.category} · {draft.carrier} · {draft.stages?.join(', ')}</p>
        {candidate && canWrite ? <form className="stack gap-2" onSubmit={event => { event.preventDefault(); void run('save') }}>
          <label>Implementation ID<input className="input" required pattern="[A-Za-z0-9_.:/\-]+" value={draft.implementationId ?? ''}
            onChange={event => setDraft({ ...draft, implementationId: event.target.value })} /></label>
          <label>Permissions (comma separated)<input className="input" value={draft.permissions?.join(',') ?? ''}
            onChange={event => setDraft({ ...draft, permissions: event.target.value ? event.target.value.split(',') : [] })} /></label>
          <button className="btn" disabled={draft === saved?.spec || Boolean(draft.permissions?.some(value => !value.trim()))}>Save draft</button>
          <button type="button" className="btn" onClick={() => setDraft(saved?.spec)}>Discard edits</button>
        </form> : <p>Read-only. Check ownership, permissions and approved schema policy.</p>}
        {impact && <>
          <p>Baseline {impact.baseline ?? 'unknown'} · {impact.inUse ? 'Referenced' : 'No reported references'}</p>
          <ul>{impact.items?.map((item, i) => <li key={i}>{item.kind} {item.name}{item.name.endsWith('@' + item.version) ? '' : '@' + item.version} · {item.path} · {item.change}</li>)}</ul>
          {saved && candidate && editable && impact.inUse === false && client.can('plugins.delete', namespace, releaseGroup) &&
            <button className="btn" onClick={() => { if (window.confirm('Delete this declaration revision?')) void run('delete') }}>Delete draft</button>}
        </>}
        {client.can('releases.read', namespace, releaseGroup) && <a href={formatCanonicalHashRoute({ view: 'releases', releaseGroup })}>Release history</a>}
      </>}
    </fieldset>
    <p role="status">{note}</p>
  </section>
}
