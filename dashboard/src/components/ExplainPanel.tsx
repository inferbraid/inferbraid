import { useState, type FormEvent } from 'react'
import { Play, Waypoints, Zap } from 'lucide-react'
import type { ExplainResponse } from '../api/types'
import { ExplainFlowView } from './playground/ExplainFlowView'
import { PlaygroundPanel, type PlaygroundModelRoute } from './playground/PlaygroundPanel'

export interface ExplainInput {
  namespace: string
  entryId: string
  path: string
  model?: string
  /** Redacted custom diagnostic headers (e.g. X-Model-Pin); auth headers are filtered out. */
  headers?: Record<string, string>
  sessionKey?: string
}

export interface ExplainPanelProps {
  entries?: Array<{ namespace: string; name: string }>
  models?: string[]
  /** Optional operationId per model so Live Playground auto-selects the protocol and path. */
  modelRoutes?: PlaygroundModelRoute[]
  /** Model selected in Models Hub; carried into the Playground without being dropped. */
  initialModel?: string
  dataBaseUrl?: string
  onExplain: (input: ExplainInput) => Promise<ExplainResponse>
}

type DiagnosticTab = 'explain' | 'try'

const BLOCKED_DIAGNOSTIC_HEADERS = new Set([
  'authorization', 'x-api-key', 'api-key', 'cookie', 'set-cookie', 'proxy-authorization',
])

export function ExplainPanel({
  entries = [],
  models = [],
  modelRoutes = [],
  initialModel,
  dataBaseUrl,
  onExplain,
}: ExplainPanelProps) {
  const [tab, setTab] = useState<DiagnosticTab>('explain')
  const [namespaceInput, setNamespace] = useState(entries[0]?.namespace ?? 'default')
  const [entryIdInput, setEntryId] = useState(entries[0]?.name ?? 'chat')
  const [path, setPath] = useState('/v1/chat/completions')
  const [modelInput, setModel] = useState(initialModel ?? '')
  const [headersText, setHeadersText] = useState('')
  const [sessionKey, setSessionKey] = useState('')
  const [result, setResult] = useState<ExplainResponse | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  const namespaces = [...new Set(entries.map((entry) => entry.namespace))]
  const namespace = namespaces.length === 0 || namespaces.includes(namespaceInput)
    ? namespaceInput
    : namespaces[0]
  const entriesInNs = entries.filter((entry) => entry.namespace === namespace)
  const entryId = entriesInNs.length === 0 || entriesInNs.some((entry) => entry.name === entryIdInput)
    ? entryIdInput
    : entriesInNs[0].name
  const modelList = [...new Set([...models, ...modelRoutes.map((route) => route.model)])]
  const model = modelInput || (modelList[0] ?? '')
  const customHeaders = parseDiagnosticHeaders(headersText)

  async function handleSubmit(e: FormEvent) {
    e.preventDefault()
    if (busy) return
    setBusy(true)
    setError(null)
    setResult(null)
    try {
      const res = await onExplain({
        namespace,
        entryId,
        path,
        model: model || undefined,
        headers: Object.keys(customHeaders).length ? customHeaders : undefined,
        sessionKey: sessionKey.trim() || undefined,
      })
      setResult(res)
    } catch (err) {
      setError(err instanceof Error ? err.message : 'explain failed')
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="space-y-5" data-testid="explain-panel">
      <div className="flex flex-wrap gap-5 border-b border-slate-200" role="tablist" aria-label="Diagnostics mode">
        <button
          type="button"
          role="tab"
          aria-selected={tab === 'explain'}
          data-testid="tab-explain-route"
          className={`-mb-px flex items-center gap-2 border-b-2 px-1 pb-3 text-sm font-semibold transition-colors ${
            tab === 'explain' ? 'border-accent text-accent' : 'border-transparent text-slate-500 hover:text-slate-950'
          }`}
          onClick={() => setTab('explain')}
        >
          <Waypoints size={15} aria-hidden="true" /> Routing Explain
        </button>
        <button
          type="button"
          role="tab"
          aria-selected={tab === 'try'}
          data-testid="tab-try-chat"
          className={`-mb-px flex items-center gap-2 border-b-2 px-1 pb-3 text-sm font-semibold transition-colors ${
            tab === 'try' ? 'border-accent text-accent' : 'border-transparent text-slate-500 hover:text-slate-950'
          }`}
          onClick={() => setTab('try')}
        >
          <Zap size={15} aria-hidden="true" /> Live Playground
        </button>
      </div>

      {tab === 'explain' ? (
        <div
          className="grid min-w-0 items-start gap-5 lg:grid-cols-[minmax(0,1fr)_minmax(0,1.3fr)]"
          role="tabpanel"
          aria-label="Explain route"
        >
          <form className="panel panel-body" onSubmit={handleSubmit} aria-labelledby="explain-input-title" aria-busy={busy}>
            <div>
              <h2 id="explain-input-title">Explain routing</h2>
              <p className="muted mt-1">Dry-run the active plan without sending inference traffic.</p>
            </div>
            <fieldset className="grid-2" disabled={busy}>
              <label>
                Namespace
                {entries.length ? (
                  <select value={namespace} onChange={(e) => setNamespace(e.target.value)} required>
                    {namespaces.map((item) => (
                      <option key={item} value={item}>{item}</option>
                    ))}
                  </select>
                ) : <input value={namespace} onChange={(e) => setNamespace(e.target.value)} required />}
              </label>
              <label>
                Entry ID
                {entries.length ? (
                  <select value={entryId} onChange={(e) => setEntryId(e.target.value)} required>
                    {entriesInNs.map((entry) => (
                      <option key={entry.name} value={entry.name}>{entry.name}</option>
                    ))}
                  </select>
                ) : <input value={entryId} onChange={(e) => setEntryId(e.target.value)} required />}
              </label>
              <label className="sm:col-span-2">
                Model
                {modelList.length ? (
                  <select value={model} onChange={(e) => setModel(e.target.value)}>
                    <option value="">Any / not set</option>
                    {modelList.map((item) => <option key={item} value={item}>{item}</option>)}
                  </select>
                ) : <input value={model} onChange={(e) => setModel(e.target.value)} placeholder="Public model name" />}
              </label>
              <label className="sm:col-span-2">
                Path
                <input value={path} onChange={(e) => setPath(e.target.value)} required />
              </label>
              <label className="sm:col-span-2">
                Custom headers (optional, one per line)
                <textarea
                  rows={2}
                  value={headersText}
                  onChange={(e) => setHeadersText(e.target.value)}
                  data-testid="field-explain-headers"
                  placeholder="X-Model-Pin: gpu-pool"
                />
              </label>
              <label className="sm:col-span-2">
                Session key (optional)
                <input
                  value={sessionKey}
                  onChange={(e) => setSessionKey(e.target.value)}
                  data-testid="field-explain-session-key"
                  placeholder="session-abc"
                />
              </label>
            </fieldset>
            <p className="muted text-xs">Authentication headers are never forwarded into a dry-run.</p>
            <div className="border-t border-slate-200 pt-4">
              <button type="submit" className="btn btn-primary" disabled={busy}>
                <Play size={16} aria-hidden="true" /> {busy ? 'Running…' : 'Run explain'}
              </button>
            </div>
          </form>
          <section className="panel panel-body" aria-labelledby="explain-result-title" aria-busy={busy}>
            <h2 id="explain-result-title">Routing trace</h2>
            {error ? <p className="error" role="alert">{error}</p> : result ? (
              <div className="stack" data-testid="explain-result">
                <div className="flex flex-wrap items-center gap-2">
                  <p className="muted">Revision <code>{result.revision}</code></p>
                  {result.stub ? <span className="badge badge-pending">Stub response</span> : null}
                </div>
                {result.message ? <p>{result.message}</p> : null}
                <ExplainFlowView
                  response={result}
                  model={model}
                  entryId={entryId}
                  customHeaders={customHeaders}
                  sessionKey={sessionKey}
                />
                <pre tabIndex={0} aria-label="Routing trace JSON" className="max-h-64 overflow-auto text-xs">{JSON.stringify(result.trace, null, 2)}</pre>
              </div>
            ) : (
              <div className="empty-state rounded-lg border border-dashed border-slate-200 bg-slate-50">
                <span className="icon-tile"><Waypoints size={20} aria-hidden="true" /></span>
                <p className="muted" role="status">{busy ? 'Running diagnostics…' : 'Run Explain to see the routing trace.'}</p>
              </div>
            )}
          </section>
        </div>
      ) : (
        <PlaygroundPanel
          models={models}
          modelRoutes={modelRoutes}
          initialModel={model || initialModel}
          dataBaseUrl={dataBaseUrl}
        />
      )}
    </div>
  )
}

function parseDiagnosticHeaders(text: string): Record<string, string> {
  const headers: Record<string, string> = {}
  for (const line of text.split(/\r?\n/)) {
    const index = line.indexOf(':')
    if (index <= 0) continue
    const name = line.slice(0, index).trim()
    const value = line.slice(index + 1).trim()
    if (!name || !value || BLOCKED_DIAGNOSTIC_HEADERS.has(name.toLowerCase())) continue
    headers[name] = value
  }
  return headers
}
