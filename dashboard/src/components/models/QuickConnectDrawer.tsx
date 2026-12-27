import { issueText } from '../../i18n/observationIssues'
import { useI18n } from '../../i18n'
import { modelsCopy } from '../../i18n/models'
import { getReleaseGroups } from '../../lib/release'
import { entryAddress } from '../../lib/entryAddress'
import { useLayoutEffect, useRef, useState } from 'react'
import { Check, Copy } from 'lucide-react'
import { formatCanonicalHashRoute } from '../../lib/hashRoute'
import type { AdminClient } from '../../api/client'
import { queryFailure } from '../../lib/availability'
import { Drawer } from '../Drawer'
import { buildConnectSnippets, type ConnectTabId } from '../../lib/codeSnippets'
import { defaultDataBaseUrl, protocolFromOperation, CALLER_KEY_PLACEHOLDER } from '../../lib/dataPlane'
import type { ResourceSelection } from '../../api/types'
import { selectionLookup } from './releaseEvidence'
import type { ModelRow } from './ModelsHubPanel'

export function QuickConnectDrawer({
  client,
  row,
  verified,
  onVerify,
  dataBaseUrl,
  onClose,
  onOpenPlayground,
}: {
  client?: AdminClient
  row: ModelRow | null
  verified?: boolean
  onVerify?: (row: ModelRow, selections?: ResourceSelection[]) => void
  dataBaseUrl?: string
  onClose: () => void
  onOpenPlayground?: (row: ModelRow) => void
}) {
  const { locale } = useI18n()
  const copy = modelsCopy[locale]
  const [check, setCheck] = useState<'checking' | 'applied' | 'draft' | 'missing' | 'pending' | 'unknown'>()
  const [error, setError] = useState<string>()
  const generation = useRef(0)
  useLayoutEffect(() => {
    const requests = generation
    return () => { requests.current++ }
  }, [client, row])

  function evidence() {
    if (error) return issueText(error, locale)
    const revision = row?.committedRevision
    switch (check) {
      case 'checking': return copy.checking
      case 'missing': return copy.noMatchingEvidenceInThisHistory
      case 'pending':
      case 'unknown': return `${copy.committedAt} ${revision} · ${check === 'pending' ? copy.notConverged : copy.applicationUnknown.toLowerCase()}`
      case 'draft': return copy.draft
      case 'applied': return `${copy.entryAndRouteAppliedAt} ${revision}`
      default: return verified === undefined ? copy.applicationUnknown
        : verified ? `${copy.entryAndRouteAppliedAt} ${revision}` : copy.draft
    }
  }

  async function verify() {
    if (!client || !row?.releaseGroup || !row.committedRevision) return
    const id = ++generation.current
    setError(undefined)
    setCheck('checking')
    try {
      const history = await client.listReleaseHistory({ releaseGroup: row.releaseGroup, limit: 50 })
      if (generation.current !== id) return
      const status = await client.getStatus(client.can('status.read') ? undefined : row.releaseGroup)
      if (generation.current !== id) return
      const group = getReleaseGroups(status).find(item => item.releaseGroup === row.releaseGroup)
      const selected = group?.desiredRevision === row.committedRevision && history.releaseGroup === row.releaseGroup
        ? history.items?.find(item => item.releaseGroup === row.releaseGroup && Boolean(item.committedAt) &&
          item.candidateRevision === row.committedRevision)?.selections : undefined
      const matches = selectionLookup(selected)(row)
      onVerify?.(row, group?.converged === true ? selected : undefined)
      if (matches === undefined) setCheck('missing')
      else if (group?.converged === true) setCheck(matches ? 'applied' : 'draft')
      else if (!matches) setCheck('missing')
      else setCheck(group?.converged === false ? 'pending' : 'unknown')
    } catch (error) {
      if (generation.current !== id) return
      onVerify?.(row)
      setCheck(undefined)
      setError(queryFailure(error))
    }
  }
  const [tab, setTab] = useState<ConnectTabId>('curl')
  const [copyState, setCopyState] = useState<'idle' | 'copied' | 'failed'>('idle')
  const baseUrl = dataBaseUrl || defaultDataBaseUrl()
  const address = row && entryAddress(baseUrl, row)
  const snippets = row && protocolFromOperation(row.operationId) && address && /^[a-zA-Z0-9._:/-]+$/.test(row.model) ? buildConnectSnippets({
    model: row.model,
    baseUrl: address,
    operationId: row.operationId,
  }) : []
  const active = snippets.find((snippet) => snippet.id === tab) ?? snippets[0]

  async function copyCode() {
    if (!active) return
    try {
      if (!navigator.clipboard?.writeText) throw new Error('clipboard unavailable')
      await navigator.clipboard.writeText(active.code)
      setCopyState('copied')
    } catch {
      setCopyState('failed')
    }
  }

  return (
    <Drawer
      open={Boolean(row)}
      title={copy.quickConnect}
      subtitle={row ? `${row.namespace}/${row.entryId} · ${row.model}` : undefined}
      onClose={onClose}
      testId="quick-connect-drawer"
    >
      {row && <div className="stack gap-2">
        <p>{evidence()} {copy.authentication} {row.authentication ?? copy.unknown}</p>
        {row.committedRevision && client?.can('releases.read', row.namespace, row.releaseGroup) &&
          <button className="btn" disabled={check === 'checking'} onClick={() => void verify()}>{copy.verifyRelease}</button>}
      </div>}
      {row && !active && <p>{protocolFromOperation(row.operationId) ? copy.checkTheListenerConcreteDnsName : copy.unsupported}</p>}
      {row && active ? (
        <div className="stack gap-3">
          <p className="muted text-sm">
            {copy.configuredOrigin} <code>{new URL(baseUrl).origin}</code> {active.id === 'curl' ? copy.curlKey : <>{copy.replace} <code>{CALLER_KEY_PLACEHOLDER}</code> {copy.withACallerApiKeyKeys}</>}
          </p>
          <p>{copy.entryPreviewListener} {row.listener} · {address}{copy.verifyTheAppliedRevisionProtocolAnd}</p>
          <p>{copy.checkDnsPortPathPrefix}</p>
          <a href={formatCanonicalHashRoute({ view: 'logs', logsFilter: { namespace: row.namespace, releaseGroup: row.releaseGroup } })}>{copy.findRequestById}</a>
          <div className="flex flex-wrap gap-4 border-b border-slate-200" role="tablist" aria-label={copy.connectSnippets}>
            {snippets.map((item) => (
              <button
                key={item.id}
                type="button"
                role="tab"
                tabIndex={tab === item.id ? 0 : -1}
                onKeyDown={(event) => {
                  const keys = ['ArrowLeft', 'ArrowRight', 'Home', 'End']
                  if (!keys.includes(event.key)) return
                  event.preventDefault()
                  const tabs = snippets
                  const index = tabs.findIndex((candidate) => candidate.id === item.id)
                  const next = event.key === 'Home' ? 0 : event.key === 'End' ? tabs.length - 1
                    : (index + (event.key === 'ArrowRight' ? 1 : -1) + tabs.length) % tabs.length
                  const button = event.currentTarget.parentElement?.querySelectorAll('button')[next]
                  button?.focus()
                  button?.click()
                }}
                aria-selected={tab === item.id}
                data-testid={`connect-tab-${item.id}`}
                onClick={() => { setTab(item.id); setCopyState('idle') }}
                className={`-mb-px border-b-2 px-1 pb-2 text-sm font-semibold transition-colors ${
                  tab === item.id
                    ? 'border-accent text-accent'
                    : 'border-transparent text-slate-500 hover:text-slate-900'
                }`}
              >
                {item.label}
              </button>
            ))}
          </div>
          <div role="tabpanel" aria-label={`${active.label} ${copy.snippet}`}>
            <pre tabIndex={0} className="overflow-x-auto rounded-lg bg-slate-950 p-3 text-xs leading-relaxed text-slate-100" data-testid="connect-code">{active.code}</pre>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <button type="button" className="btn btn-secondary" data-testid="copy-connect-code" onClick={() => void copyCode()}>
              {copyState === 'copied' ? <><Check size={14} aria-hidden="true" /> {copy.copied}</> : <><Copy size={14} aria-hidden="true" /> {copy.copyCode}</>}
            </button>
            {copyState === 'failed' ? <span className="error text-xs" role="status">{copy.copyFailedSelectTheCodeAnd}</span> : null}
            {onOpenPlayground ? (
              <button
                type="button"
                className="btn btn-ghost text-xs"
                data-testid="connect-try-playground"
                onClick={() => onOpenPlayground(row)}
              >
                {copy.tryInPlayground}
              </button>
            ) : null}
          </div>
        </div>
      ) : null}
    </Drawer>
  )
}
