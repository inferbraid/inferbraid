/** Resolve the data-plane base URL for Try Request. */
export function defaultDataBaseUrl(env: { VITE_DATA_BASE_URL?: string } = import.meta.env): string {
  const configured = env.VITE_DATA_BASE_URL?.trim()
  if (configured) return configured.replace(/\/$/, '')
  if (typeof window === 'undefined') return 'http://127.0.0.1:18080'
  const { protocol, hostname, port } = window.location
  if (port === '19090' || port === '9090') {
    return `${protocol}//${hostname}:18080`
  }
  if (!port || port === '80' || port === '443') {
    return `${protocol}//${hostname}:18080`
  }
  return `${protocol}//${hostname}:18080`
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
  const path = input.path?.trim() || '/v1/chat/completions'
  const url = `${input.baseUrl.replace(/\/$/, '')}${path.startsWith('/') ? path : `/${path}`}`
  const started = performance.now()
  const response = await fetchImpl(url, {
    method: 'POST',
    headers: {
      Authorization: `Bearer ${input.apiKey}`,
      'Content-Type': 'application/json',
    },
    body: JSON.stringify({
      model: input.model,
      messages: [{ role: 'user', content: input.message }],
      max_tokens: 64,
    }),
  })
  const raw = await response.text()
  const durationMs = Math.round(performance.now() - started)
  let body: unknown = raw
  try {
    body = JSON.parse(raw)
  } catch {
    // keep raw text
  }
  return { ok: response.ok, status: response.status, durationMs, body, raw }
}
