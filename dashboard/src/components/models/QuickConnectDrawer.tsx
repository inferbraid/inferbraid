import { useEffect, useState } from 'react'
import { Check, Copy } from 'lucide-react'
import { Drawer } from '../Drawer'
import { buildConnectSnippets, CONNECT_TABS, type ConnectTabId } from '../../lib/codeSnippets'
import { defaultDataBaseUrl, CALLER_KEY_PLACEHOLDER } from '../../lib/dataPlane'
import type { ModelRow } from './ModelsHubPanel'

export function QuickConnectDrawer({
  row,
  dataBaseUrl,
  onClose,
  onOpenPlayground,
}: {
  row: ModelRow | null
  dataBaseUrl?: string
  onClose: () => void
  onOpenPlayground?: (model: string) => void
}) {
  const [tab, setTab] = useState<ConnectTabId>('curl')
  const [copyState, setCopyState] = useState<'idle' | 'copied' | 'failed'>('idle')
  const baseUrl = dataBaseUrl || defaultDataBaseUrl()
  const snippets = row ? buildConnectSnippets({
    model: row.model,
    baseUrl,
    operationId: row.operationId,
  }) : []
  const active = snippets.find((snippet) => snippet.id === tab) ?? snippets[0]

  useEffect(() => {
    setCopyState('idle')
    setTab('curl')
  }, [row?.namespace, row?.routeName, row?.model])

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
      {row && active ? (
        <div className="stack gap-3">
          <p className="muted text-sm">
            Data plane <code>{baseUrl}</code>. Replace <code>{CALLER_KEY_PLACEHOLDER}</code> with a Caller API key; keys are never stored by this console.
          </p>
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
