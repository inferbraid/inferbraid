import { useState } from 'react'
import type { AdminClient } from '../api/client'
import type { ExecutionPage, ExecutionScope } from '../api/types'
import { queryFailure } from '../lib/availability'
import { actionIssue, unknownSupport, type Capabilities } from '../lib/capabilities'
import { formatCanonicalHashRoute } from '../lib/hashRoute'

export function ExecutionEvidence({ client, access, initial }: {
  client: AdminClient; access: Capabilities; initial: Partial<ExecutionScope>
}) {
  const [scope, setScope] = useState<ExecutionScope>({
    namespace: initial.namespace ?? '', releaseGroup: initial.releaseGroup ?? '', requestId: initial.requestId ?? '',
  })
  const [page, setPage] = useState<ExecutionPage>()
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const { namespace, releaseGroup, requestId, attemptId } = scope
  const feature = access.features['telemetry.executions']
  const issue = !feature ? unknownSupport : namespace && releaseGroup
    ? actionIssue(access, 'telemetry.executions', namespace, releaseGroup) ||
      (feature.enabled === false ? 'Execution collection disabled.' :
        feature.enabled !== true || feature.applied === false ? 'Execution collection not confirmed.' :
        feature.queryable !== true ? 'Execution query unavailable.' : '') : ''

  async function lookup() {
    if (busy || issue) return
    setBusy(true)
    setError('')
    setPage(undefined)
    try {
      const result = await client.executions(scope)
      if (!Array.isArray(result.items) || result.items.some(row =>
        row.namespace !== namespace || row.releaseGroup !== releaseGroup || row.requestId !== requestId ||
        (attemptId && row.attemptId !== attemptId))) throw Error('Execution scope mismatch')
      setPage(result)
    } catch (err) { setError(queryFailure(err)) }
    finally { setBusy(false) }
  }

  return <details className="panel panel-body" open={Boolean(initial.requestId)}>
    <summary>Execution evidence</summary>
    <form onSubmit={event => { event.preventDefault(); void lookup() }}>
      <fieldset className="flex flex-wrap gap-2" disabled={busy}>
        {(['namespace', 'releaseGroup', 'requestId', 'attemptId'] as const).map(field =>
          <label key={field}>{field}<input className="input" required={field !== 'attemptId'}
            value={scope[field] ?? ''} onChange={event => {
              setScope({ ...scope, [field]: event.target.value.trim() })
              setPage(undefined)
              setError('')
            }} /></label>)}
        {!issue && <button className="btn">Look up execution</button>}
      </fieldset>
    </form>
    <p role="status">{issue || error}</p>
    {!issue && page && <>
      <p>Source {page.sourceVersion} · as of {page.asOfUnixMs} ms · retention {page.retentionMs} ms · watermark {page.watermarkUnixMs ?? 'unknown'} · dropped {page.dropped ?? 'unknown'} {page.truncated && '· truncated'}</p>
      {page.items.length > 0 && client.can('catalog.read', namespace, releaseGroup) &&
        <a href={formatCanonicalHashRoute({ view: 'plugins' })}>Current plugin catalog</a>}
      {!page.items.length && <p>{page.reason === 'expired' ? 'Evidence expired.' : page.reason === 'delayed' ? 'Reporting delayed.' :
        page.reason === 'disabled' ? 'Collection disabled.' : 'No evidence. Execution and revision unknown.'}</p>}
      <ol>{page.items.map((row, index) => <li key={index}>
        {row.attemptId ?? 'Request'} · {row.revision ?? 'unknown revision'} · {row.stage} {row.phase} {row.result} · {row.implementationId ?? row.implementation} {row.version} · {row.durationUs ?? 'unknown'} µs
      </li>)}</ol>
      {client.can('releases.read', namespace, releaseGroup) &&
        <a href={formatCanonicalHashRoute({ view: 'releases', releaseGroup })}>Release history</a>}
    </>}
  </details>
}
