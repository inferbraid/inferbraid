import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ExplainPanel } from '../ExplainPanel'
import type { ExplainResponse } from '../../api/types'

const entries = [{ namespace: 'default', name: 'chat' }]
const modelRoutes = [
  { model: 'demo-model', operationId: 'openai.chat' },
  { model: 'resp-model', operationId: 'openai.responses' },
  { model: 'claude-model', operationId: 'anthropic.messages' },
]

const trace: ExplainResponse = {
  revision: 'base-1',
  trace: {
    mode: 'explain',
    redacted: true,
    sideEffects: [],
    selected: { poolId: 'gpu-pool', endpointId: 'gpu-pool/ep-1', endpointGeneration: '3' },
    events: [
      { stage: 'RequestAdmit', mountId: 'admit', status: 'unsupported', detail: { reason: 'side_effect_stage_skipped' } },
      { stage: 'Match', mountId: 'weighted', status: 'evaluated', detail: { before: ['gpu-pool', 'backup'], after: ['gpu-pool', 'backup'] } },
      { stage: 'Filter', mountId: 'healthy', status: 'evaluated', detail: { before: ['gpu-pool', 'backup'], after: ['gpu-pool'] } },
      { stage: 'Select', mountId: 'weighted', status: 'evaluated', detail: { selectedId: 'gpu-pool' } },
      { stage: 'Filter', mountId: 'l2-healthy', status: 'evaluated', detail: { before: ['ep-1', 'ep-2'], after: ['ep-1'] } },
      { stage: 'Score', mountId: 'prefix-cache', status: 'evaluated', detail: { scores: [{ candidateId: 'ep-1', score: 0.9 }] } },
    ],
  },
}

const sse = [
  'data: {"choices":[{"delta":{"content":"Hel"}}]}\n\n',
  'data: {"choices":[{"delta":{"content":"lo"}}]}\n\n',
  'data: {"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2}}\n\n',
  'data: [DONE]\n\n',
].join('')

describe('Playground tabs and routing explain', () => {
  afterEach(() => vi.unstubAllGlobals())

  it('keeps the underline tabs and renders the old explain stub without crashing', async () => {
    const user = userEvent.setup()
    const onExplain = vi.fn().mockResolvedValue({
      revision: 'base-1', stub: true, message: 'Explain is stubbed until I-03 full diagnostics are available.',
      trace: { stages: [], note: 'stub' },
    })
    render(<ExplainPanel entries={entries} models={['demo-model']} onExplain={onExplain} />)
    expect(screen.getByTestId('tab-explain-route')).toHaveAttribute('aria-selected', 'true')
    expect(screen.queryByTestId('try-request-form')).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: /run explain/i }))
    expect(await screen.findByTestId('explain-result')).toHaveTextContent(/stub/i)
    expect(screen.getByTestId('explain-flow')).toBeInTheDocument()
    await user.click(screen.getByTestId('tab-try-chat'))
    expect(screen.getByTestId('tab-try-chat')).toHaveAttribute('aria-selected', 'true')
    expect(screen.getByTestId('try-request-form')).toBeInTheDocument()
    expect(screen.getByTestId('field-try-model')).toBeInTheDocument()
    expect(screen.getByTestId('field-try-path')).toBeInTheDocument()
  })

  it('sends entry, model, redacted custom headers, and session key to the dry-run and highlights candidate changes', async () => {
    const user = userEvent.setup()
    const onExplain = vi.fn().mockResolvedValue(trace)
    render(<ExplainPanel entries={entries} models={['demo-model']} modelRoutes={modelRoutes} onExplain={onExplain} />)
    await user.type(screen.getByTestId('field-explain-headers'), 'X-Model-Pin: gpu-pool\nAuthorization: Bearer should-not-forward')
    await user.type(screen.getByTestId('field-explain-session-key'), 'sess-1')
    await user.click(screen.getByRole('button', { name: /run explain/i }))
    await waitFor(() => expect(onExplain).toHaveBeenCalled())
    expect(onExplain.mock.calls[0][0]).toMatchObject({
      namespace: 'default',
      entryId: 'chat',
      path: '/v1/chat/completions',
      headers: { 'X-Model-Pin': 'gpu-pool' },
      sessionKey: 'sess-1',
    })
    expect(onExplain.mock.calls[0][0].headers.Authorization).toBeUndefined()
    const flow = screen.getByTestId('explain-flow')
    for (const lane of ['entry-match', 'l1', 'l2', 'execution']) {
      expect(within(flow).getByTestId(`explain-stage-${lane}`)).toBeInTheDocument()
    }
    expect(within(flow).getAllByTestId('explain-change-l1').length).toBeGreaterThan(0)
    expect(within(flow).getAllByTestId('explain-change-l2').length).toBeGreaterThan(0)
    expect(flow).toHaveTextContent('candidates 2 → 1')
    expect(flow).toHaveTextContent('Pool gpu-pool')
  })

  it('auto-selects protocol and path from the model operationId', async () => {
    const user = userEvent.setup()
    render(<ExplainPanel entries={entries} models={[]} modelRoutes={modelRoutes} onExplain={vi.fn()} initialModel="resp-model" />)
    await user.click(screen.getByTestId('tab-try-chat'))
    expect(screen.getByTestId('field-try-protocol')).toHaveValue('openai.responses')
    expect(screen.getByTestId('field-try-path')).toHaveValue('/v1/responses')
    await user.selectOptions(screen.getByTestId('field-try-model'), 'claude-model')
    expect(screen.getByTestId('field-try-protocol')).toHaveValue('anthropic.messages')
    expect(screen.getByTestId('field-try-path')).toHaveValue('/v1/messages')
    expect(screen.getByTestId('curl-export')).toHaveTextContent('/v1/messages')
  })
})

describe('Live playground', () => {
  afterEach(() => vi.unstubAllGlobals())

  it('streams SSE, keeps multi-turn context and system prompt, and shows TTFT / Tokens/s / raw usage', async () => {
    const requests: Array<{ url: string; body: Record<string, unknown> }> = []
    vi.stubGlobal('fetch', async (input: string | URL | Request, init?: RequestInit) => {
      requests.push({ url: String(input), body: JSON.parse(String(init?.body)) })
      return new Response(sse, { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
    })
    const user = userEvent.setup()
    render(<ExplainPanel entries={entries} models={['demo-model']} modelRoutes={modelRoutes} onExplain={vi.fn()} dataBaseUrl="http://gw.test:18080" />)
    await user.click(screen.getByTestId('tab-try-chat'))
    await user.type(screen.getByTestId('field-try-api-key'), 'ib-test')
    await user.type(screen.getByTestId('field-try-system'), 'Be brief')
    await user.clear(screen.getByTestId('field-try-message'))
    await user.type(screen.getByTestId('field-try-message'), 'first')
    await user.click(screen.getByRole('button', { name: /send request/i }))
    expect(await screen.findByTestId('playground-metrics')).toBeInTheDocument()
    expect(screen.getByTestId('playground-usage')).toHaveTextContent('prompt_tokens')
    expect(screen.getByTestId('playground-metrics')).toHaveTextContent('TTFT')
    expect(screen.getByTestId('playground-metrics')).toHaveTextContent('Tokens/s')
    expect(screen.getByTestId('playground-transcript')).toHaveTextContent('Hello')
    expect(requests[0].url).toBe('http://gw.test:18080/v1/chat/completions')
    expect(requests[0].body.messages).toEqual([
      { role: 'system', content: 'Be brief' },
      { role: 'user', content: 'first' },
    ])
    await user.type(screen.getByTestId('field-try-message'), 'second')
    await user.click(screen.getByRole('button', { name: /send request/i }))
    await waitFor(() => expect(requests).toHaveLength(2))
    expect(requests[1].body.messages).toEqual([
      { role: 'system', content: 'Be brief' },
      { role: 'user', content: 'first' },
      { role: 'assistant', content: 'Hello' },
      { role: 'user', content: 'second' },
    ])
    await user.click(screen.getByTestId('clear-playground'))
    expect(screen.queryByTestId('playground-metrics')).not.toBeInTheDocument()
  })

  it('gives actionable CORS guidance and a terminal curl instead of asking for wildcard CORS', async () => {
    vi.stubGlobal('fetch', async () => { throw new TypeError('Failed to fetch') })
    const user = userEvent.setup()
    render(<ExplainPanel entries={entries} models={['demo-model']} onExplain={vi.fn()} dataBaseUrl="http://gw.test:18080" />)
    await user.click(screen.getByTestId('tab-try-chat'))
    await user.type(screen.getByTestId('field-try-api-key'), 'ib-test')
    await user.click(screen.getByRole('button', { name: /send request/i }))
    expect(await screen.findByTestId('cors-guidance')).toHaveTextContent('Do not enable a wildcard')
    expect(screen.getByTestId('cors-curl')).toHaveTextContent('curl -sS')
    expect(screen.getByTestId('cors-curl')).toHaveTextContent('$CALLER_API_KEY')
  })
})

it('sends one vector input without SSE and blocks unsupported model operations', async () => {
  const user = userEvent.setup()
  const fetchImpl = vi.fn(async (_url: RequestInfo | URL, _init?: RequestInit) =>
    Response.json({ data: [{ embedding: [0.5] }] }))
  vi.stubGlobal('fetch', fetchImpl)
  try {
    render(<ExplainPanel entries={entries} onExplain={vi.fn()} initialModel="vector" modelRoutes={[
      { model: 'vector', operationId: 'openai.embeddings' }, { model: 'rank', operationId: 'rerank.v1' },
    ]} />)
    await user.click(screen.getByTestId('tab-try-chat'))
    expect(screen.getByTestId('field-try-path')).toHaveValue('/v1/embeddings')
    expect(screen.getByTestId('field-try-stream')).toBeDisabled()
    await user.type(screen.getByTestId('field-try-api-key'), 'fake-key')
    const send = screen.getByRole('button', { name: /send request/i })
    await user.click(send)
    expect(await screen.findByTestId('playground-metrics')).toHaveTextContent('0.5')
    const [url, init] = fetchImpl.mock.calls[0]
    expect(String(url)).toMatch(/\/v1\/embeddings$/)
    expect(JSON.parse(String(init?.body))).toEqual({ model: 'vector', input: ['Hello'] })
    await user.selectOptions(screen.getByTestId('field-try-model'), 'rank')
    expect(send).toBeDisabled()
    expect(screen.getByTestId('export-curl')).toBeDisabled()
    expect(screen.queryByTestId('curl-export')).toBeNull()
    expect(fetchImpl).toHaveBeenCalledTimes(1)
  } finally { vi.unstubAllGlobals() }
})
