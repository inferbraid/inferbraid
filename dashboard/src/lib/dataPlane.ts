/** Resolve the data-plane base URL for Try Request. */
export function defaultDataBaseUrl(env: { VITE_DATA_BASE_URL?: string } = import.meta.env): string {
  const configured = env.VITE_DATA_BASE_URL?.trim()
  if (configured) return configured.replace(/\/$/, '')
  if (typeof window === 'undefined') return 'http://127.0.0.1:18080'
  const { protocol, hostname, port } = window.location
  return `${protocol}//${hostname}:${port === '9090' ? '8080' : '18080'}`
}

export interface TryChatInput {
  baseUrl: string
  apiKey: string
  model: string
  message: string
  path?: string
}

export interface TryChatResult {
  ok: boolean
  status: number
  durationMs: number
  body: unknown
  raw: string
}

/** Send one non-streaming chat completion through the data plane. */
export async function tryChatCompletion(
  input: TryChatInput,
  fetchImpl: typeof fetch = fetch,
): Promise<TryChatResult> {
  const result = await runPlaygroundRequest({
    baseUrl: input.baseUrl,
    apiKey: input.apiKey,
    model: input.model,
    message: input.message,
    path: input.path,
    protocol: 'openai.chat',
    stream: false,
  }, fetchImpl)
  return {
    ok: result.ok,
    status: result.status,
    durationMs: result.durationMs,
    body: result.body,
    raw: result.raw,
  }
}

// ---------------------------------------------------------------------------
// Multi-protocol playground requests
// ---------------------------------------------------------------------------

export type PlaygroundProtocol = 'openai.chat' | 'openai.embeddings' | 'openai.responses' | 'anthropic.messages'

export const PLAYGROUND_PROTOCOLS: PlaygroundProtocol[] = [
  'openai.chat', 'openai.embeddings', 'openai.responses', 'anthropic.messages',
]

export const PROTOCOL_LABELS: Record<PlaygroundProtocol, string> = {
  'openai.embeddings': 'OpenAI Embeddings',
  'openai.chat': 'OpenAI Chat Completions',
  'openai.responses': 'OpenAI Responses',
  'anthropic.messages': 'Anthropic Messages',
}

/** Placeholder used in generated snippets; never a real caller key. */
export const CALLER_KEY_PLACEHOLDER = 'YOUR_CALLER_API_KEY'
/** Shell variable used by generated curl commands; never a real caller key. */
export const CALLER_KEY_ENV = '$CALLER_API_KEY'

export interface PlaygroundMessage {
  role: 'system' | 'user' | 'assistant'
  content: string
}

export interface PlaygroundRequestInput {
  baseUrl: string
  apiKey: string
  model: string
  protocol?: PlaygroundProtocol
  /** Multi-turn conversation, including an optional system prompt. */
  messages?: PlaygroundMessage[]
  /** Single-message shorthand (kept for simple callers). */
  message?: string
  stream?: boolean
  maxTokens?: number
  /** Custom headers such as X-Model-Pin or the entry session header. */
  headers?: Record<string, string>
  path?: string
  signal?: AbortSignal
}

export interface BuiltPlaygroundRequest {
  url: string
  path: string
  protocol: PlaygroundProtocol
  headers: Record<string, string>
  body: Record<string, unknown>
}

export function protocolFromOperation(operationId?: string): PlaygroundProtocol | undefined {
  return PLAYGROUND_PROTOCOLS.find(protocol => protocol === operationId)
}

export function protocolPath(protocol: PlaygroundProtocol): string {
  switch (protocol) {
    case 'openai.embeddings': return '/v1/embeddings'
    case 'openai.responses': return '/v1/responses'
    case 'anthropic.messages': return '/v1/messages'
    default: return '/v1/chat/completions'
  }
}

export function protocolFromPath(path: string): PlaygroundProtocol | undefined {
  return PLAYGROUND_PROTOCOLS.find(protocol => path.endsWith(protocolPath(protocol)))
}

/** Build the exact URL, headers, and wire body for one protocol. */
export function buildPlaygroundRequest(input: PlaygroundRequestInput): BuiltPlaygroundRequest {
  const protocol = input.protocol ?? 'openai.chat'
  const path = input.path?.trim() || protocolPath(protocol)
  const url = `${input.baseUrl.replace(/\/$/, '')}${path.startsWith('/') ? path : `/${path}`}`
  const headers: Record<string, string> = {
    Authorization: `Bearer ${input.apiKey}`,
    'Content-Type': 'application/json',
  }
  if (protocol === 'anthropic.messages') headers['anthropic-version'] = '2023-06-01'
  // Custom headers are caller-controlled diagnostics only; never let them replace
  // the host-authenticated Authorization or the content type.
  for (const [name, value] of Object.entries(input.headers ?? {})) {
    if (!name || !value) continue
    if (name.toLowerCase() === 'authorization' || name.toLowerCase() === 'content-type') continue
    headers[name] = value
  }
  const messages = input.messages?.length
    ? input.messages
    : [{ role: 'user' as const, content: input.message?.trim() || 'ping' }]
  const system = messages.find((entry) => entry.role === 'system')?.content
  const conversation = messages
    .filter((entry) => entry.role !== 'system')
    .map((entry) => ({ role: entry.role, content: entry.content }))
  const maxTokens = input.maxTokens ?? 512

  let body: Record<string, unknown>
  const prompt = conversation.filter(entry => entry.role === 'user').at(-1)?.content ?? 'ping'
  switch (protocol) {
    case 'openai.embeddings':
      body = { model: input.model, input: [prompt] }
      break
    case 'openai.responses':
      body = {
        model: input.model,
        input: prompt,
        store: false,
        stream: input.stream === true,
        max_output_tokens: maxTokens,
      }
      if (system) body.instructions = system
      break
    case 'anthropic.messages':
      body = {
        model: input.model,
        messages: conversation,
        max_tokens: maxTokens,
        stream: input.stream === true,
      }
      if (system) body.system = system
      break
    default:
      body = {
        model: input.model,
        messages,
        max_tokens: maxTokens,
        stream: input.stream === true,
      }
  }
  return { url, path, protocol, headers, body }
}

/** Terminal-runnable curl export. No wildcard CORS or server-side change required. */
export function buildCurlCommand(input: PlaygroundRequestInput): string {
  const built = buildPlaygroundRequest({ ...input, apiKey: CALLER_KEY_ENV })
  const body = JSON.stringify(built.body, null, 2).replace(/'/g, `'\\''`)
  const lines = [`curl -sS '${quoteShell(built.url)}' \\`, `  -X POST \\`]
  for (const [name, value] of Object.entries(built.headers)) {
    const header = name === 'Authorization'
      ? `"Authorization: Bearer ${CALLER_KEY_ENV}"`
      : `'${quoteShell(`${name}: ${value}`)}'`
    lines.push(`  -H ${header} \\`)
  }
  lines.push(`  -d '${body}'`)
  lines.unshift('# export CALLER_API_KEY=YOUR_CALLER_API_KEY')
  return lines.join('\n')
}

function quoteShell(value: string): string {
  return value.replace(/'/g, `'\\''`)
}

/** Guidance for a browser CORS preflight failure; never asks for wildcard CORS. */
export function corsGuidance(baseUrl: string, adminOrigin?: string): string {
  const origin = adminOrigin ?? (typeof window !== 'undefined' ? window.location.origin : 'the Dashboard origin')
  return `The browser blocked the cross-origin request to ${baseUrl} (CORS preflight). Allow exactly ${origin} on the data plane, or run the exported curl command from a terminal. Do not enable a wildcard Access-Control-Allow-Origin: *.`
}

export function isCorsLikeError(message: string): boolean {
  return /failed to fetch|networkerror|cors|preflight|load failed/i.test(message)
}

// ---------------------------------------------------------------------------
// Streaming reader, browser TTFT, and authoritative usage
// ---------------------------------------------------------------------------

export interface PlaygroundUsage {
  /** Raw upstream usage object, kept verbatim for display. */
  raw: unknown
  /** null preserves missing / not-applicable; 0 stays distinct. */
  inputTokens: number | null
  outputTokens: number | null
}

export interface PlaygroundResult extends TryChatResult {
  stream: boolean
  protocol: PlaygroundProtocol
  /** Browser-measured time to the first received body chunk (streaming only). */
  ttftMs?: number
  totalMs: number
  tokensPerSecond?: number
  usage?: PlaygroundUsage
  /** Accumulated assistant text across stream chunks. */
  text: string
  /** Bounded parsed SSE event payloads. */
  events: unknown[]
}

export interface PlaygroundRunOptions {
  onChunk?: (piece: string, elapsedMs: number) => void
  now?: () => number
  /** Bounded retention of parsed events and raw text. */
  maxEvents?: number
  maxRawBytes?: number
}

const DEFAULT_MAX_EVENTS = 200
const DEFAULT_MAX_RAW_BYTES = 256 * 1024

/** Send one request through the host-controlled data-plane transport and read the response. */
export async function runPlaygroundRequest(
  input: PlaygroundRequestInput,
  fetchImpl: typeof fetch = fetch,
  options: PlaygroundRunOptions = {},
): Promise<PlaygroundResult> {
  const built = buildPlaygroundRequest(input)
  const now = options.now ?? (() => performance.now())
  const started = now()
  const response = await fetchImpl(built.url, {
    method: 'POST',
    headers: built.headers,
    body: JSON.stringify(built.body),
    signal: input.signal,
  })
  const stream = built.body.stream === true
  let ttftMs: number | undefined
  let raw = ''
  let text = ''
  const events: unknown[] = []
  let usage: PlaygroundUsage | undefined
  let body: unknown = null
  const maxEvents = options.maxEvents ?? DEFAULT_MAX_EVENTS
  const maxRawBytes = options.maxRawBytes ?? DEFAULT_MAX_RAW_BYTES

  const consume = (payload: unknown) => {
    if (!payload || typeof payload !== 'object') return
    if (events.length < maxEvents) events.push(payload)
    const piece = extractStreamText(built.protocol, payload)
    if (piece) {
      text += piece
      options.onChunk?.(piece, Math.round(now() - started))
    }
    const found = extractUsage(payload)
    if (found) usage = found
  }

  const consumeFrame = (frame: string) => {
    const data = frame
      .split(/\r?\n/)
      .filter((line) => line.startsWith('data:'))
      .map((line) => line.slice(5).trimStart())
      .join('\n')
      .trim()
    if (!data || data === '[DONE]') return
    try {
      consume(JSON.parse(data))
    } catch {
      // Ignore non-JSON keepalive frames; the raw text is still bounded and visible.
    }
  }

  if (stream && response.body) {
    const reader = response.body.getReader()
    const decoder = new TextDecoder()
    let buffer = ''
    try {
      for (;;) {
        const { done, value } = await reader.read()
        if (done) break
        const chunk = decoder.decode(value, { stream: true })
        if (!chunk) continue
        if (ttftMs === undefined) ttftMs = Math.round(now() - started)
        if (raw.length < maxRawBytes) raw += chunk.slice(0, maxRawBytes - raw.length)
        buffer += chunk
        let boundary = buffer.search(/\r?\n\r?\n/)
        while (boundary >= 0) {
          const frame = buffer.slice(0, boundary)
          buffer = buffer.slice(boundary + (buffer.slice(boundary).startsWith('\r\n\r\n') ? 4 : 2))
          consumeFrame(frame)
          boundary = buffer.search(/\r?\n\r?\n/)
        }
      }
      const tail = decoder.decode()
      buffer += tail
      if (buffer.trim()) consumeFrame(buffer)
    } finally {
      try {
        reader.releaseLock?.()
      } catch {
        // A cancelled or errored reader may already be detached; nothing to clean up.
      }
    }
    body = events
  } else {
    raw = await response.text()
    if (stream && raw && ttftMs === undefined) ttftMs = Math.round(now() - started)
    if (raw.length > maxRawBytes) raw = raw.slice(0, maxRawBytes)
    try {
      body = JSON.parse(raw)
    } catch {
      body = raw
    }
    const parsed = stream ? undefined : body
    text = extractResponseText(built.protocol, parsed)
    usage = extractUsage(parsed)
    if (stream) {
      // Some local mock servers send newline-delimited JSON without SSE framing.
      for (const line of raw.split(/\r?\n/)) {
        const trimmed = line.startsWith('data:') ? line.slice(5).trim() : line.trim()
        if (!trimmed || trimmed === '[DONE]') continue
        try {
          const payload: unknown = JSON.parse(trimmed)
          if (payload && typeof payload === 'object') consume(payload)
        } catch {
          // Not JSON; ignore.
        }
      }
      body = events
    }
  }

  const durationMs = Math.round(now() - started)
  const outputTokens = usage?.outputTokens ?? null
  const decodingMs = ttftMs !== undefined ? Math.max(0, durationMs - ttftMs) : 0
  const tokensPerSecond = outputTokens !== null && outputTokens > 0 && decodingMs > 0
    ? Math.round((outputTokens / decodingMs) * 1000 * 10) / 10
    : undefined
  return {
    ok: response.ok,
    status: response.status,
    durationMs,
    totalMs: durationMs,
    ttftMs,
    tokensPerSecond,
    usage,
    body,
    raw,
    text,
    events,
    stream,
    protocol: built.protocol,
  }
}

/** Assistant text from a non-streaming protocol response. */
export function extractResponseText(protocol: PlaygroundProtocol, payload: unknown): string {
  if (!payload || typeof payload !== 'object') return ''
  const value = payload as Record<string, unknown>
  if (protocol === 'openai.responses') {
    const output = Array.isArray(value.output) ? value.output : []
    let combined = typeof value.output_text === 'string' ? value.output_text : ''
    for (const item of output) {
      if (!item || typeof item !== 'object') continue
      const block = item as Record<string, unknown>
      if (typeof block.text === 'string') combined += block.text
      const content = Array.isArray(block.content) ? block.content : []
      for (const part of content) {
        if (part && typeof part === 'object' && typeof (part as Record<string, unknown>).text === 'string') {
          combined += (part as Record<string, unknown>).text as string
        }
      }
    }
    return combined
  }
  if (protocol === 'anthropic.messages') {
    const content = Array.isArray(value.content) ? value.content : []
    return content
      .map((part) => part && typeof part === 'object' && typeof (part as Record<string, unknown>).text === 'string'
        ? (part as Record<string, unknown>).text as string
        : '')
      .join('')
  }
  const choices = Array.isArray(value.choices) ? value.choices : []
  const first = choices[0]
  if (!first || typeof first !== 'object') return ''
  const message = (first as Record<string, unknown>).message
  if (message && typeof message === 'object') {
    const content = (message as Record<string, unknown>).content
    return typeof content === 'string' ? content : ''
  }
  return ''
}

/** Assistant text delta from one SSE event. */
export function extractStreamText(protocol: PlaygroundProtocol, payload: unknown): string {
  if (!payload || typeof payload !== 'object') return ''
  const value = payload as Record<string, unknown>
  if (protocol === 'openai.responses') {
    if (value.type === 'response.output_text.delta' && typeof value.delta === 'string') return value.delta
    return ''
  }
  if (protocol === 'anthropic.messages') {
    if (value.type === 'content_block_delta' && value.delta && typeof value.delta === 'object') {
      const delta = value.delta as Record<string, unknown>
      return typeof delta.text === 'string' ? delta.text : ''
    }
    return ''
  }
  const choices = Array.isArray(value.choices) ? value.choices : []
  const first = choices[0]
  if (!first || typeof first !== 'object') return ''
  const delta = (first as Record<string, unknown>).delta
  if (delta && typeof delta === 'object') {
    const content = (delta as Record<string, unknown>).content
    return typeof content === 'string' ? content : ''
  }
  return ''
}

/** Preserve the upstream usage object verbatim; missing tokens stay null, zero stays zero. */
export function extractUsage(payload: unknown): PlaygroundUsage | undefined {
  if (!payload || typeof payload !== 'object') return undefined
  const value = payload as Record<string, unknown>
  const candidates: unknown[] = [value.usage]
  if (value.message && typeof value.message === 'object') {
    candidates.push((value.message as Record<string, unknown>).usage)
  }
  if (value.response && typeof value.response === 'object') {
    candidates.push((value.response as Record<string, unknown>).usage)
  }
  const raw = candidates.find((candidate) => candidate && typeof candidate === 'object')
  if (!raw) return undefined
  const usage = raw as Record<string, unknown>
  const numberOrNull = (...keys: string[]): number | null => {
    for (const key of keys) {
      const found = usage[key]
      if (typeof found === 'number' && Number.isFinite(found)) return found
    }
    return null
  }
  return {
    raw,
    inputTokens: numberOrNull('prompt_tokens', 'input_tokens', 'inputTokens'),
    outputTokens: numberOrNull('completion_tokens', 'output_tokens', 'outputTokens'),
  }
}
