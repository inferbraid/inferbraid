import { getReleaseGroups } from '../../lib/release'
import { entryAddress } from '../../lib/entryAddress'
import { useState } from 'react'
import { Check, Copy } from 'lucide-react'
import { formatCanonicalHashRoute } from '../../lib/hashRoute'
import type { AdminClient } from '../../api/client'
import { queryFailure } from '../../lib/availability'
import { Drawer } from '../Drawer'
import { buildConnectSnippets, CONNECT_TABS, type ConnectTabId } from '../../lib/codeSnippets'
import { defaultDataBaseUrl, CALLER_KEY_PLACEHOLDER } from '../../lib/dataPlane'
import type { ModelRow } from './ModelsHubPanel'

export function QuickConnectDrawer({
  client,
  row,
  dataBaseUrl,
  onClose,
  onOpenPlayground,
}: {
  client?: AdminClient
  row: ModelRow | null
  dataBaseUrl?: string
  onClose: () => void
  onOpenPlayground?: (model: string) => void
}) {
  const [evidence, setEvidence] = useState('Application unknown')
  async function verify() {
    if (!client || !row?.releaseGroup || !row.committedRevision) return
    setEvidence('Checking…')
    try {
      const history = await client.listReleaseHistory({ releaseGroup: row.releaseGroup, limit: 50 })
      const status = await client.getStatus(client.can('status.read') ? undefined : row.releaseGroup)
      const group = getReleaseGroups(status).find(item => item.releaseGroup === row.releaseGroup)
      const selected = group?.desiredRevision === row.committedRevision && history.releaseGroup === row.releaseGroup && history.items?.find(item =>
        item.releaseGroup === row.releaseGroup && Boolean(item.committedAt) && item.candidateRevision === row.committedRevision)?.selections
      const matches = (kind: string, name: string, revision?: string) => selected && revision && selected.some(item =>
        item.namespace === row.namespace && [kind, kind === 'entry' ? 'Entry' : 'ModelRoute'].includes(item.kind) && item.name === name && item.revision === revision)
      setEvidence(matches('entry', row.entryId, row.entryRevision) && matches('route', row.routeName, row.revision)
        ? (group?.converged === true ? 'Entry and route applied at ' + row.committedRevision
          : 'Committed at ' + row.committedRevision +
            (group?.converged === false ? ' · not converged' : ' · application unknown'))
        : 'No matching evidence in this history page.')
    } catch (error) { setEvidence(queryFailure(error)) }
  }
  const [tab, setTab] = useState<ConnectTabId>('curl')
  const [copyState, setCopyState] = useState<'idle' | 'copied' | 'failed'>('idle')
  const baseUrl = dataBaseUrl || defaultDataBaseUrl()
  const address = row && entryAddress(baseUrl, row)
  const snippets = row && address && /^[a-zA-Z0-9._:/-]+$/.test(row.model) ? buildConnectSnippets({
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
      title="Quick connect"
      subtitle={row ? `${row.namespace}/${row.entryId} · ${row.model}` : undefined}
      onClose={onClose}
      testId="quick-connect-drawer"
    >
      {row && !active && <p>Check the listener, concrete DNS name, path prefix and model.</p>}
      {row && active ? (
        <div className="stack gap-3">
          <p className="muted text-sm">
            Configured origin <code>{new URL(baseUrl).origin}</code>. Replace <code>{CALLER_KEY_PLACEHOLDER}</code> with a Caller API key; keys are never stored by this console.
          </p>
          <p>Entry preview · listener {row.listener} · {address}. Verify the applied revision, protocol and caller authentication before use.</p>
          <p>{evidence} · Authentication {row.authentication ?? 'unknown'}</p>
          {row.committedRevision && client?.can('releases.read', row.namespace, row.releaseGroup) &&
            <button className="btn" disabled={evidence === 'Checking…'} onClick={() => void verify()}>Verify release</button>}
          <p>404? Check DNS, port, path prefix and proxy Host preservation. Forward X-Request-ID from the response and disable SSE buffering.</p>
          <a href={formatCanonicalHashRoute({ view: 'logs', logsFilter: { namespace: row.namespace, releaseGroup: row.releaseGroup } })}>Find request by ID</a>
          <div className="flex flex-wrap gap-4 border-b border-slate-200" role="tablist" aria-label="Connect snippets">
            {CONNECT_TABS.map((item) => (
              <button
                key={item.id}
                type="button"
                role="tab"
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
          <div role="tabpanel" aria-label={`${active.label} snippet`}>
            <pre className="overflow-x-auto rounded-lg bg-slate-950 p-3 text-xs leading-relaxed text-slate-100" data-testid="connect-code">{active.code}</pre>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <button type="button" className="btn btn-secondary" data-testid="copy-connect-code" onClick={() => void copyCode()}>
              {copyState === 'copied' ? <><Check size={14} aria-hidden="true" /> Copied</> : <><Copy size={14} aria-hidden="true" /> Copy code</>}
            </button>
            {copyState === 'failed' ? <span className="error text-xs" role="status">Copy failed — select the code and copy manually.</span> : null}
            {onOpenPlayground ? (
              <button
                type="button"
                className="btn btn-ghost text-xs"
                data-testid="connect-try-playground"
                onClick={() => onOpenPlayground(row.model)}
              >
                Try in playground
              </button>
            ) : null}
          </div>
        </div>
      ) : null}
    </Drawer>
  )
}
