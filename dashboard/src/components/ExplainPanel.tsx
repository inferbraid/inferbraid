import { useState, type FormEvent } from 'react'
import { Play, Waypoints, Zap } from 'lucide-react'
import type { ExplainResponse } from '../api/types'
import { defaultDataBaseUrl, tryChatCompletion, type TryChatResult } from '../lib/dataPlane'

export interface ExplainPanelProps {
  entries?: Array<{ namespace: string; name: string }>
  models?: string[]
  onExplain: (input: {
    namespace: string
    entryId: string
    path: string
    model?: string
  }) => Promise<ExplainResponse>
}

type DiagnosticTab = 'explain' | 'try'

export function ExplainPanel({ entries = [], models = [], onExplain }: ExplainPanelProps) {
  const [tab, setTab] = useState<DiagnosticTab>('explain')
  const [namespaceInput, setNamespace] = useState(entries[0]?.namespace ?? 'default')
  const [entryIdInput, setEntryId] = useState(entries[0]?.name ?? 'chat')
  const [path, setPath] = useState('/v1/chat/completions')
  const [modelInput, setModel] = useState('')
  const [result, setResult] = useState<ExplainResponse | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  const [dataUrl, setDataUrl] = useState(() => defaultDataBaseUrl())
  const [apiKey, setApiKey] = useState('')
  const [message, setMessage] = useState('你好')
  const [tryBusy, setTryBusy] = useState(false)
  const [tryError, setTryError] = useState<string | null>(null)
  const [tryResult, setTryResult] = useState<TryChatResult | null>(null)

  const namespaces = [...new Set(entries.map((entry) => entry.namespace))]
  const namespace = namespaces.length === 0 || namespaces.includes(namespaceInput)
    ? namespaceInput
    : namespaces[0]
  const entriesInNs = entries.filter((entry) => entry.namespace === namespace)
  const entryId = entriesInNs.length === 0 || entriesInNs.some((entry) => entry.name === entryIdInput)
    ? entryIdInput
    : entriesInNs[0].name
  const model = modelInput || (models[0] ?? '')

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
      })
      setResult(res)
    } catch (err) {
      setError(err instanceof Error ? err.message : 'explain failed')
    } finally {
      setBusy(false)
    }
  }

  async function handleTry(e: FormEvent) {
    e.preventDefault()
    if (tryBusy) return
    if (!apiKey.trim()) {
      setTryError('Caller API key is required.')
      return
    }
    if (!model.trim()) {
      setTryError('Select or enter a model name.')
      return
    }
    setTryBusy(true)
    setTryError(null)
    setTryResult(null)
    try {
      setTryResult(await tryChatCompletion({
        baseUrl: dataUrl,
        apiKey: apiKey.trim(),
        model: model.trim(),
        message: message.trim() || 'ping',
        path,
      }))
    } catch (err) {
      const msg = err instanceof Error ? err.message : 'request failed'
      setTryError(/failed to fetch|networkerror/i.test(msg)
        ? `${msg}. Check that the data-plane URL (${dataUrl}) is reachable and on the same host as this console.`
        : msg)
    } finally {
      setTryBusy(false)
    }
  }

  return (
    <div className="space-y-5" data-testid="explain-panel">
      <div
        className="inline-flex rounded-xl border border-slate-200 bg-white p-1 shadow-xs"
        role="tablist"
        aria-label="Diagnostics mode"
      >
        <button
          type="button"
          role="tab"
          aria-selected={tab === 'explain'}
          data-testid="tab-explain-route"
          className={`inline-flex items-center gap-2 rounded-lg px-4 py-2 text-sm font-semibold transition-colors ${
            tab === 'explain'
              ? 'bg-accent text-white shadow-xs'
              : 'text-slate-600 hover:bg-slate-100 hover:text-slate-950'
          }`}
          onClick={() => setTab('explain')}
        >
          <Waypoints size={15} aria-hidden="true" /> Explain route (dry-run)
        </button>
        <button
          type="button"
          role="tab"
          aria-selected={tab === 'try'}
          data-testid="tab-try-chat"
          className={`inline-flex items-center gap-2 rounded-lg px-4 py-2 text-sm font-semibold transition-colors ${
            tab === 'try'
              ? 'bg-accent text-white shadow-xs'
              : 'text-slate-600 hover:bg-slate-100 hover:text-slate-950'
          }`}
          onClick={() => setTab('try')}
        >
          <Zap size={15} aria-hidden="true" /> Try chat (live)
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
                Path
                <input value={path} onChange={(e) => setPath(e.target.value)} required />
              </label>
              <label className="sm:col-span-2">
                Model
                {models.length ? (
                  <select value={model} onChange={(e) => setModel(e.target.value)}>
                    <option value="">Any / not set</option>
                    {models.map((item) => <option key={item} value={item}>{item}</option>)}
                  </select>
                ) : <input value={model} onChange={(e) => setModel(e.target.value)} placeholder="Public model name" />}
              </label>
            </fieldset>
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
                <pre tabIndex={0} aria-label="Routing trace JSON">{JSON.stringify(result.trace, null, 2)}</pre>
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
        <div
          className="grid min-w-0 items-start gap-5 lg:grid-cols-[minmax(0,1fr)_minmax(0,1.3fr)]"
          role="tabpanel"
          aria-label="Try chat"
        >
          <form className="panel panel-body" onSubmit={handleTry} aria-labelledby="try-input-title" aria-busy={tryBusy} data-testid="try-request-form">
            <div>
              <h2 id="try-input-title">Try a live request</h2>
              <p className="muted mt-1">
                Calls the data plane directly using a key from <strong>Caller API keys</strong>. Access logs appear in the gateway log when an observer is mounted.
              </p>
            </div>
            <fieldset className="grid-2" disabled={tryBusy}>
              <label className="sm:col-span-2">
                Data-plane base URL
                <input value={dataUrl} onChange={(e) => setDataUrl(e.target.value)} data-testid="field-data-url" required />
              </label>
              <label>
                Model
                {models.length ? (
                  <select value={model} onChange={(e) => setModel(e.target.value)} data-testid="field-try-model" required>
                    {models.map((item) => <option key={item} value={item}>{item}</option>)}
                  </select>
                ) : (
                  <input value={model} onChange={(e) => setModel(e.target.value)} data-testid="field-try-model" placeholder="Public model name" required />
                )}
              </label>
              <label>
                Path
                <input value={path} onChange={(e) => setPath(e.target.value)} data-testid="field-try-path" required />
              </label>
              <label className="sm:col-span-2">
                Caller API key
                <input
                  type="password"
                  autoComplete="off"
                  value={apiKey}
                  onChange={(e) => setApiKey(e.target.value)}
                  data-testid="field-try-api-key"
                  placeholder="ib-key-…"
                  required
                />
              </label>
              <label className="sm:col-span-2">
                Message
                <textarea
                  rows={4}
                  value={message}
                  onChange={(e) => setMessage(e.target.value)}
                  data-testid="field-try-message"
                />
              </label>
            </fieldset>
            <div className="border-t border-slate-200 pt-4">
              <button type="submit" className="btn btn-primary" disabled={tryBusy}>
                <Zap size={16} aria-hidden="true" /> {tryBusy ? 'Sending…' : 'Send chat'}
              </button>
            </div>
          </form>
          <section className="panel panel-body" aria-labelledby="try-result-title" aria-busy={tryBusy}>
            <h2 id="try-result-title">Response</h2>
            {tryError ? <p className="error" role="alert">{tryError}</p> : null}
            {tryResult ? (
              <div className="stack" data-testid="try-result">
                <p className={tryResult.ok ? 'ok' : 'error'}>
                  HTTP {tryResult.status} · {tryResult.durationMs} ms
                </p>
                <pre tabIndex={0} aria-label="Chat response JSON">
                  {typeof tryResult.body === 'string'
                    ? tryResult.body
                    : JSON.stringify(tryResult.body, null, 2)}
                </pre>
              </div>
            ) : (
              <div className="empty-state rounded-lg border border-dashed border-slate-200 bg-slate-50">
                <span className="icon-tile"><Zap size={20} aria-hidden="true" /></span>
                <p className="muted" role="status">{tryBusy ? 'Waiting for upstream…' : 'Send a chat to inspect latency and body.'}</p>
              </div>
            )}
          </section>
        </div>
      )}
    </div>
  )
}
