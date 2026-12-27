import { useI18n } from '../../i18n'
import { modelsCopy } from '../../i18n/models'
import { playgroundCopy } from '../../i18n/playground'
import { useMemo, useState, type FormEvent } from 'react'
import { Copy, Eraser, Send, Zap } from 'lucide-react'
import {
  buildCurlCommand,
  CALLER_KEY_ENV,
  corsGuidance,
  defaultDataBaseUrl,
  isCorsLikeError,
  PLAYGROUND_PROTOCOLS,
  PROTOCOL_LABELS,
  protocolFromOperation,
  protocolPath,
  runPlaygroundRequest,
  type PlaygroundMessage,
  type PlaygroundProtocol,
  type PlaygroundResult,
} from '../../lib/dataPlane'

export interface PlaygroundModelRoute {
  model: string
  operationId?: string
  /** null marks an invalid entry. Legacy protocol-only callers omit the address. */
  baseUrl?: string | null
  stale?: boolean
}

export interface PlaygroundPanelProps {
  models?: string[]
  /** Optional operationId per model, used to auto-select protocol and path. */
  modelRoutes?: PlaygroundModelRoute[]
  initialModel?: string
  dataBaseUrl?: string
  fetchImpl?: typeof fetch
}

export function PlaygroundPanel({
  models = [],
  modelRoutes = [],
  initialModel,
  dataBaseUrl,
  fetchImpl,
}: PlaygroundPanelProps) {
  const { locale } = useI18n()
  const copy = playgroundCopy[locale]
  const [override, setOverride] = useState<string>()
  const [apiKey, setApiKey] = useState('')
  const [modelInput, setModel] = useState(initialModel || models[0] || '')
  const [manualProtocol, setProtocol] = useState<PlaygroundProtocol>('openai.chat')
  const [pathOverride, setPathOverride] = useState<string | undefined>()
  const [stream, setStream] = useState(true)
  const [systemPrompt, setSystemPrompt] = useState('')
  const [conversation, setConversation] = useState<PlaygroundMessage[]>([])
  const [draft, setDraft] = useState(copy.hello)
  const [headersText, setHeadersText] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [result, setResult] = useState<PlaygroundResult | null>(null)
  const [streamingText, setStreamingText] = useState('')
  const [copied, setCopied] = useState(false)

  const modelList = useMemo(() => [...new Set([...models, ...modelRoutes.map((route) => route.model)])], [models, modelRoutes])
  const model = modelInput || modelList[0] || ''
  const candidates = modelRoutes.filter(item => item.model === model)
  const route = candidates[0]
  const reselect = route?.stale || (modelList.length > 0 && !modelList.includes(model)) ||
    candidates.some(item => item.operationId !== route.operationId)
  const automatic = reselect || candidates.length > 1 || route?.baseUrl === null
    ? '' : route?.baseUrl ?? dataBaseUrl ?? defaultDataBaseUrl()
  const dataUrl = override ?? automatic
  const [credentialUrl, setCredentialUrl] = useState(dataUrl)
  // Reset before rendering the new target, including changes from a refreshed snapshot.
  if (credentialUrl !== dataUrl) {
    setCredentialUrl(dataUrl)
    setApiKey('')
    setHeadersText('')
    setCopied(false)
  }
  const protocol = reselect ? undefined : route ? protocolFromOperation(route.operationId) : manualProtocol
  const ready = Boolean(protocol && validBaseUrl(dataUrl))
  const embedding = protocol === 'openai.embeddings'
  const path = protocol ? pathOverride ?? protocolPath(protocol) : ''
  const customHeaders = useMemo(() => parseHeaders(headersText), [headersText])
  const curl = ready ? buildCurlCommand({
    baseUrl: dataUrl,
    apiKey: CALLER_KEY_ENV,
    model,
    protocol,
    path,
    stream,
    headers: customHeaders,
    messages: outgoingMessages(systemPrompt, conversation, draft),
  }) : ''
  const corsHint = locale === 'zh-CN' ? copy.cors : corsGuidance(dataUrl)

  function selectModel(next: string) {
    setModel(next)
    setConversation([])
    setResult(null)
    setError(null)
    setCopied(false)
    setPathOverride(undefined)
  }

  function selectProtocol(next: PlaygroundProtocol) {
    setProtocol(next)
    setPathOverride(undefined)
  }

  async function handleSubmit(event: FormEvent) {
    event.preventDefault()
    if (busy || !ready || !protocol) return
    if (!apiKey.trim()) {
      setError(copy.callerApiKeyIsRequired)
      return
    }
    if (!model.trim()) {
      setError(copy.selectOrEnterAModelName)
      return
    }
    const outgoing = outgoingMessages(systemPrompt, conversation, draft)
    const userText = draft.trim() || 'ping'
    if (!embedding) {
      setConversation((prev) => [...prev, { role: 'user', content: userText }])
      setDraft('')
    }
    setBusy(true)
    setError(null)
    setResult(null)
    setStreamingText('')
    try {
      const res = await runPlaygroundRequest({
        baseUrl: dataUrl,
        apiKey: apiKey.trim(),
        model: model.trim(),
        protocol,
        path,
        stream,
        headers: customHeaders,
        messages: outgoing,
      }, fetchImpl ?? fetch, {
        onChunk: (piece) => setStreamingText((prev) => prev + piece),
      })
      setResult(res)
      if (embedding) return
      const assistantText = res.text || (typeof res.body === 'string' ? res.body : '')
      setConversation((prev) => [...prev, {
        role: 'assistant',
        content: assistantText || (res.ok ? '(no text content returned)' : `HTTP ${res.status}`),
      }])
    } catch (err) {
      const message = err instanceof Error ? err.message : copy.failed
      setError(isCorsLikeError(message) ? `${message}. ${corsHint}` : message)
    } finally {
      setBusy(false)
      setStreamingText('')
    }
  }

  async function copyCurl() {
    try {
      await navigator.clipboard?.writeText(curl)
      setCopied(true)
    } catch {
      setCopied(false)
    }
  }

  return (
    <div className="grid min-w-0 items-start gap-5 lg:grid-cols-[minmax(0,1fr)_minmax(0,1.3fr)]" role="tabpanel" aria-label={copy.tryChat}>
      <form className="panel panel-body" onSubmit={handleSubmit} aria-labelledby="try-input-title" aria-busy={busy} data-testid="try-request-form">
        <div>
          <h2 id="try-input-title">{copy.livePlayground}</h2>
          <p className="muted mt-1">
            {copy.callsTheDataPlaneDirectlyWith}
          </p>
        </div>
        <fieldset className="grid-2" disabled={busy}>
          <label className="sm:col-span-2">
            {copy.dataPlaneBaseUrl}
            <input value={dataUrl} onChange={(e) => setOverride(e.target.value)} data-testid="field-data-url" required />
          </label>
          <div className="sm:col-span-2 muted text-xs">
            {override !== undefined && <>
              <span>{copy.manualAddress}</span>{' '}
              <button className="btn btn-ghost" type="button" onClick={() => setOverride(undefined)}>{copy.automaticAddress}</button>
            </>}
            <p>{copy.keyScope}</p>
          </div>
          <label>
            {copy.model}
            {modelList.length ? (
              <select value={model} onChange={(e) => selectModel(e.target.value)} data-testid="field-try-model" required>
                {!modelList.includes(model) && <option disabled value={model}>{model}</option>}
                {modelList.map((item) => <option key={item} value={item}>{item}</option>)}
              </select>
            ) : (
              <input value={modelInput} onChange={(e) => setModel(e.target.value)} data-testid="field-try-model" placeholder={copy.publicModelName} required />
            )}
          </label>
          <label>
            {copy.protocol}
            <select disabled={Boolean(route)} value={protocol ?? ''} onChange={(e) => selectProtocol(e.target.value as PlaygroundProtocol)} data-testid="field-try-protocol">
              {!protocol && <option value="">{route?.operationId || '—'}</option>}
              {PLAYGROUND_PROTOCOLS.map((item) => <option key={item} value={item}>{PROTOCOL_LABELS[item]}</option>)}
            </select>
          </label>
          <label className="sm:col-span-2">
            {copy.path}
            <input
              disabled={Boolean(route)} value={path}
              onChange={(e) => setPathOverride(e.target.value)}
              data-testid="field-try-path"
              className="font-mono text-xs"
              required
            />
          </label>
          <label className="sm:col-span-2">
            {copy.callerApiKey}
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
            {copy.systemPromptOptional}
            <textarea rows={2} disabled={embedding} value={systemPrompt} onChange={(e) => setSystemPrompt(e.target.value)} data-testid="field-try-system" placeholder={copy.youAreAHelpfulAssistant} />
          </label>
          <label className="sm:col-span-2">
            {copy.customHeadersOptionalOnePerLine}
            <textarea
              rows={2}
              value={headersText}
              onChange={(e) => setHeadersText(e.target.value)}
              data-testid="field-try-headers"
              placeholder="X-Model-Pin: gpu-pool"
            />
          </label>
          <label className="sm:col-span-2 choice">
            <input type="checkbox" disabled={embedding} checked={!embedding && stream} onChange={(e) => setStream(e.target.checked)} data-testid="field-try-stream" />
            <span><strong>{copy.streamSse}</strong> {copy.measureBrowserFirstChunkTtft}</span>
          </label>
          <label className="sm:col-span-2">
            {copy.message}
            <textarea rows={3} value={draft} onChange={(e) => setDraft(e.target.value)} data-testid="field-try-message" />
          </label>
        </fieldset>
        <div className="flex flex-wrap gap-2 border-t border-slate-200 pt-4">
          <button type="submit" className="btn btn-primary" disabled={busy || !ready}>
            <Zap size={16} aria-hidden="true" /> {busy ? copy.sending : copy.sendRequest}
          </button>
          <button type="button" className="btn" onClick={() => { setConversation([]); setResult(null); setError(null) }} data-testid="clear-playground">
            <Eraser size={15} aria-hidden="true" /> {copy.clearConversation}
          </button>
          <button type="button" className="btn btn-ghost" disabled={!ready} onClick={() => void copyCurl()} data-testid="export-curl">
            <Copy size={15} aria-hidden="true" /> {copied ? copy.copiedCurl : copy.exportCurl}
          </button>
        </div>
        {ready
          ? <pre className="overflow-x-auto rounded-lg bg-slate-950 p-3 text-xs text-slate-100" data-testid="curl-export">{curl}</pre>
          : <p role="status">{reselect ? modelsCopy[locale].reselectRoute
            : !protocol ? modelsCopy[locale].unsupported : copy.unavailableAddress}</p>}
      </form>

      <section className="panel panel-body" aria-labelledby="try-result-title" aria-busy={busy}>
        <h2 id="try-result-title">{copy.response}</h2>
        {error ? (
          <div className="stack gap-2" role="alert">
            <p className="error">{error}</p>
            {isCorsLikeError(error) ? (
              <div className="stack gap-2" data-testid="cors-guidance">
                <p className="muted text-xs">{corsHint}</p>
                <pre className="overflow-x-auto rounded-lg bg-slate-950 p-3 text-xs text-slate-100" data-testid="cors-curl">{curl}</pre>
              </div>
            ) : null}
          </div>
        ) : null}
        <div className="stack gap-2" data-testid="playground-transcript">
          {conversation.map((message, index) => (
            <p key={`${message.role}-${index}`} className="text-xs" data-testid={`playground-turn-${message.role}`}>
              <strong>{message.role === 'user' ? copy.you : copy.assistant}:</strong> {message.content}
            </p>
          ))}
          {streamingText ? <p className="text-xs" data-testid="playground-output"><strong>{copy.assistantStreaming}</strong> {streamingText}</p> : null}
        </div>
        {result ? (
          <div className="stack gap-2" data-testid="playground-metrics">
            <p className={result.ok ? 'ok' : 'error'}>
              HTTP {result.status} · {result.totalMs} ms · {result.protocol}
            </p>
            <div className="flex flex-wrap gap-2 text-xs">
              <span className="badge badge-neutral">TTFT {result.ttftMs != null ? `${result.ttftMs} ms` : copy.nonStreaming}</span>
              <span className="badge badge-neutral">{copy.total} {result.totalMs} ms</span>
              <span className="badge badge-neutral">{copy.tokensS} {result.tokensPerSecond ?? '—'}</span>
              <span className="badge badge-neutral">{copy.events} {result.events.length}</span>
            </div>
            <div data-testid="playground-usage">
              <p className="muted text-xs">{copy.upstreamUsageRawFieldsNoEstimates}</p>
              <pre tabIndex={0} aria-label={copy.upstreamUsageJson} className="text-xs">
                {result.usage ? JSON.stringify(result.usage.raw, null, 2) : '—'}
              </pre>
            </div>
            <pre tabIndex={0} aria-label={copy.chatResponseJson} className="max-h-64 overflow-auto text-xs">
              {typeof result.body === 'string' ? result.body : JSON.stringify(result.body, null, 2)}
            </pre>
          </div>
        ) : (
          <div className="empty-state rounded-lg border border-dashed border-slate-200 bg-slate-50">
            <span className="icon-tile"><Send size={20} aria-hidden="true" /></span>
            <p className="muted" role="status">{busy ? copy.waitingForUpstream : copy.sendARequestToInspectLatency}</p>
          </div>
        )}
      </section>
    </div>
  )
}

function validBaseUrl(value: string) {
  try {
    const url = new URL(value)
    return ['http:', 'https:'].includes(url.protocol) && !url.username && !url.password && !url.search && !url.hash
  } catch { return false }
}

function outgoingMessages(systemPrompt: string, conversation: PlaygroundMessage[], draft: string): PlaygroundMessage[] {
  return [
    ...(systemPrompt.trim() ? [{ role: 'system' as const, content: systemPrompt.trim() }] : []),
    ...conversation,
    { role: 'user' as const, content: draft.trim() || 'ping' },
  ]
}

function parseHeaders(text: string): Record<string, string> {
  const headers: Record<string, string> = {}
  for (const line of text.split(/\r?\n/)) {
    const index = line.indexOf(':')
    if (index <= 0) continue
    const name = line.slice(0, index).trim()
    const value = line.slice(index + 1).trim()
    if (name && value) headers[name] = value
  }
  return headers
}
