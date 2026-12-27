import { useI18n } from '../i18n'
import { playgroundCopy } from '../i18n/playground'
import { issueText } from '../i18n/observationIssues'
import { queryFailure } from '../lib/availability'
import { gatewayExplain } from '../api/projections'
import { useState, type FormEvent } from 'react'
import { Play, Waypoints, Zap } from 'lucide-react'
import type { ExplainResponse } from '../api/types'
import { ExplainFlowView } from './playground/ExplainFlowView'
import { protocolFromOperation, protocolPath } from '../lib/dataPlane'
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
  const { locale } = useI18n()
  const copy = playgroundCopy[locale]
  const [tab, setTab] = useState<DiagnosticTab>(initialModel ? 'try' : 'explain')
  const [namespaceInput, setNamespace] = useState(entries[0]?.namespace ?? 'default')
  const [entryIdInput, setEntryId] = useState(entries[0]?.name ?? 'chat')
  const [customPath, setPath] = useState<string>()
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
  const route = modelRoutes.find(item => item.model === model)
  const protocol = route ? protocolFromOperation(route.operationId) : 'openai.chat'
  const path = customPath ?? (protocol ? protocolPath(protocol) : '')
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
      setResult(gatewayExplain(res))
    } catch (err) {
      setError(queryFailure(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="space-y-5" data-testid="explain-panel">
      <div className="flex flex-wrap gap-5 border-b border-slate-200" role="tablist" aria-label={copy.diagnostics}>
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
          <Waypoints size={15} aria-hidden="true" /> {copy.routeTab}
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
          <Zap size={15} aria-hidden="true" /> {copy.liveTab}
        </button>
      </div>

      {tab === 'explain' ? (
        <div
          className="grid min-w-0 items-start gap-5 lg:grid-cols-[minmax(0,1fr)_minmax(0,1.3fr)]"
          role="tabpanel"
          aria-label={copy.routeLabel}
        >
          <form className="panel panel-body" onSubmit={handleSubmit} aria-labelledby="explain-input-title" aria-busy={busy}>
            <div>
              <h2 id="explain-input-title">{copy.explainTitle}</h2>
              <p className="muted mt-1">{copy.explainHint}</p>
            </div>
            <fieldset className="grid-2" disabled={busy}>
              <label>
                {copy.namespaceLabel}
                {entries.length ? (
                  <select value={namespace} onChange={(e) => setNamespace(e.target.value)} required>
                    {namespaces.map((item) => (
                      <option key={item} value={item}>{item}</option>
                    ))}
                  </select>
                ) : <input value={namespace} onChange={(e) => setNamespace(e.target.value)} required />}
              </label>
              <label>
                {copy.entryLabel}
                {entries.length ? (
                  <select value={entryId} onChange={(e) => setEntryId(e.target.value)} required>
                    {entriesInNs.map((entry) => (
                      <option key={entry.name} value={entry.name}>{entry.name}</option>
                    ))}
                  </select>
                ) : <input value={entryId} onChange={(e) => setEntryId(e.target.value)} required />}
              </label>
              <label className="sm:col-span-2">
                {copy.model}
                {modelList.length ? (
                  <select value={model} onChange={(e) => { setModel(e.target.value); setPath(undefined) }}>
                    <option value="">{copy.anyModel}</option>
                    {modelList.map((item) => <option key={item} value={item}>{item}</option>)}
                  </select>
                ) : <input value={model} onChange={(e) => { setModel(e.target.value); setPath(undefined) }} placeholder={copy.publicModelName} />}
              </label>
              <label className="sm:col-span-2">
                {copy.pathLabel}
                <input value={path} onChange={(e) => setPath(e.target.value)} required />
              </label>
              <label className="sm:col-span-2">
                {copy.headersLabel}
                <textarea
                  rows={2}
                  value={headersText}
                  onChange={(e) => setHeadersText(e.target.value)}
                  data-testid="field-explain-headers"
                  placeholder="X-Model-Pin: gpu-pool"
                />
              </label>
              <label className="sm:col-span-2">
                {copy.sessionLabel}
                <input
                  value={sessionKey}
                  onChange={(e) => setSessionKey(e.target.value)}
                  data-testid="field-explain-session-key"
                  placeholder="session-abc"
                />
              </label>
            </fieldset>
            <p className="muted text-xs">{copy.safetyHint}</p>
            <div className="border-t border-slate-200 pt-4">
              <button type="submit" className="btn btn-primary" disabled={busy}>
                <Play size={16} aria-hidden="true" /> {busy ? copy.running : copy.run}
              </button>
            </div>
          </form>
          <section className="panel panel-body" aria-labelledby="explain-result-title" aria-busy={busy}>
            <h2 id="explain-result-title">{copy.traceTitle}</h2>
            {error ? <p className="error" role="alert">{issueText(error, locale)}</p> : result ? (
              <div className="stack" data-testid="explain-result">
                <div className="flex flex-wrap items-center gap-2">
                  <p className="muted">{copy.revisionLabel} <code>{result.revision}</code></p>
                  {result.stub ? <span className="badge badge-pending">{copy.stub}</span> : null}
                </div>
                <ExplainFlowView
                  response={result}
                  model={model}
                  entryId={entryId}
                />
              </div>
            ) : (
              <div className="empty-state rounded-lg border border-dashed border-slate-200 bg-slate-50">
                <span className="icon-tile"><Waypoints size={20} aria-hidden="true" /></span>
                <p className="muted" role="status">{busy ? copy.diagnosing : copy.emptyTrace}</p>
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
