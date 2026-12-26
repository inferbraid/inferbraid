import { issueText } from '../i18n/observationIssues'
import { useI18n } from '../i18n'
import { observeCopy } from '../i18n/observe'
import { useState } from 'react'
import type { AdminClient } from '../api/client'
import type { ExecutionPage, ExecutionScope } from '../api/types'
import { queryFailure } from '../lib/availability'
import { current, expired, actionIssue, unknownSupport, type Capabilities } from '../lib/capabilities'
import { formatCanonicalHashRoute } from '../lib/hashRoute'

export function ExecutionEvidence({ client, access, initial }: {
  client: AdminClient; access: Capabilities; initial: Partial<ExecutionScope>
}) {
  const { locale } = useI18n()
  const copy = observeCopy[locale]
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
      (feature.enabled === false ? copy.executionCollectionDisabled :
        feature.enabled !== true || feature.applied === false ? copy.executionCollectionNotConfirmed :
        feature.queryable !== true ? copy.executionQueryUnavailable : '') : ''

  const labels = { namespace: copy.namespace, releaseGroup: copy.releaseGroup, requestId: copy.requestId, attemptId: copy.attemptId }

  async function lookup() {
    if (busy || issue || !namespace || !releaseGroup || !requestId) return
    if (!current(access)) { setError(expired); return }
    setBusy(true)
    setError('')
    setPage(undefined)
    try {
      const result = await client.executions(scope)
      if (!Array.isArray(result.items) || result.items.some(row =>
        row.namespace !== namespace || row.releaseGroup !== releaseGroup || row.requestId !== requestId ||
        (attemptId && row.attemptId !== attemptId))) throw Error('Execution scope mismatch')
      if (!current(access)) { setError(expired); return }
      setPage(result)
    } catch (err) { setError(queryFailure(err)) }
    finally { setBusy(false) }
  }

  return <details className="panel panel-body wrap-anywhere" open={Boolean(initial.requestId)}>
    <summary>{copy.executionEvidence}</summary>
    <form onSubmit={event => { event.preventDefault(); void lookup() }}>
      <fieldset className="flex min-w-0 flex-wrap items-end gap-2" disabled={busy}>
        {(['namespace', 'releaseGroup', 'requestId', 'attemptId'] as const).map(field =>
          <label key={field} className="min-w-0 max-w-full">{labels[field]}<input className="input" required={field !== 'attemptId'}
            value={scope[field] ?? ''} onChange={event => {
              setScope({ ...scope, [field]: event.target.value.trim() })
              setPage(undefined)
              setError('')
            }} /></label>)}
        {!issue && <button className="btn">{copy.lookUpExecution}</button>}
      </fieldset>
    </form>
    <p role="status">{issueText(issue || error, locale)}</p>
    {!issue && page && <>
      <p>{copy.source} {page.sourceVersion} {copy.asOf} {page.asOfUnixMs} {copy.msRetention} {page.retentionMs} {copy.msWatermark} {page.watermarkUnixMs ?? copy.unknown} {copy.dropped} {page.dropped ?? copy.unknown} {page.truncated && copy.truncated}</p>
      {page.items.length > 0 && client.can('catalog.read', namespace, releaseGroup) &&
        <a href={formatCanonicalHashRoute({ view: 'plugins' })}>{copy.currentPluginCatalog}</a>}
      {!page.items.length && <p>{page.reason === 'expired' ? copy.evidenceExpired : page.reason === 'delayed' ? copy.reportingDelayed :
        page.reason === 'disabled' ? copy.collectionDisabled : copy.noEvidenceExecutionAndRevisionUnknown}</p>}
      <ol>{page.items.map((row, index) => <li key={index}>
        {row.attemptId ?? copy.request} · {row.revision ?? copy.unknownRevision} · {row.stage} {row.phase} {row.result} · {row.implementationId ?? row.implementation} {row.version} · {row.durationUs ?? copy.unknown} µs
      </li>)}</ol>
      {client.can('releases.read', namespace, releaseGroup) &&
        <a href={formatCanonicalHashRoute({ view: 'releases', releaseGroup })}>{copy.releaseHistory}</a>}
    </>}
  </details>
}
