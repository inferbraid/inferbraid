import { describe, expect, it, vi } from 'vitest'
import {
  buildCurlCommand,
  buildPlaygroundRequest,
  corsGuidance,
  extractResponseText,
  extractUsage,
  isCorsLikeError,
  protocolFromOperation,
  protocolPath,
  runPlaygroundRequest,
} from './dataPlane'

const base = {
  baseUrl: 'http://gw.test:18080',
  apiKey: 'ib-test',
  model: 'demo-model',
}

describe('multi-protocol request construction', () => {
  it('maps operationId to protocol and path', () => {
    expect(protocolFromOperation('openai.responses')).toBe('openai.responses')
    expect(protocolFromOperation('anthropic.messages')).toBe('anthropic.messages')
    expect(protocolFromOperation('openai.chat')).toBe('openai.chat')
    expect(protocolPath('anthropic.messages')).toBe('/v1/messages')
  })

  it.each([
    ['openai.chat', '/v1/chat/completions'],
    ['openai.responses', '/v1/responses'],
    ['anthropic.messages', '/v1/messages'],
  ] as const)('builds %s body and path', (protocol, path) => {
    const built = buildPlaygroundRequest({
      ...base,
      protocol,
      stream: true,
      messages: [
        { role: 'system', content: 'Be brief' },
        { role: 'user', content: 'hi' },
        { role: 'assistant', content: 'hello' },
        { role: 'user', content: 'again' },
      ],
      headers: { 'X-Model-Pin': 'gpu-pool', Authorization: 'Bearer evil' },
    })
    expect(built.url).toBe(`http://gw.test:18080${path}`)
    expect(built.headers.Authorization).toBe('Bearer ib-test')
    expect(built.headers['X-Model-Pin']).toBe('gpu-pool')
    expect(built.body.model).toBe('demo-model')
    expect(built.body.stream).toBe(true)
    if (protocol === 'openai.chat') {
      expect(built.body.messages).toHaveLength(4)
    } else if (protocol === 'openai.responses') {
      expect(built.body).toMatchObject({ store: false, input: 'again', instructions: 'Be brief' })
    } else {
      expect(built.body.messages ?? built.body.input).toHaveLength(3)
      expect(built.body.system ?? built.body.instructions).toBe('Be brief')
    }
    if (protocol === 'anthropic.messages') {
      expect(built.headers['anthropic-version']).toBe('2023-06-01')
    }
  })

  it('exports a terminal-runnable curl with a key placeholder and no real key', () => {
    const command = buildCurlCommand({ ...base, protocol: 'openai.responses', stream: false })
    expect(command).toContain('curl -sS')
    expect(command).toContain('/v1/responses')
    expect(command).toContain('$CALLER_API_KEY')
    expect(command).toContain('demo-model')
    expect(command).not.toContain('ib-test')
    expect(corsGuidance('http://gw.test:18080', 'http://dashboard.test:19090'))
      .toContain('Do not enable a wildcard')
    expect(isCorsLikeError('Failed to fetch')).toBe(true)
  })
})

describe('SSE streaming reader', () => {
  it('measures browser first-chunk TTFT, total time, Tokens/s, and raw upstream usage', async () => {
    const sse = [
      'data: {"choices":[{"delta":{"content":"Hel"}}]}\n\n',
      'data: {"choices":[{"delta":{"content":"lo"}}]}\n\n',
      'data: {"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2}}\n\n',
      'data: [DONE]\n\n',
    ].join('')
    const fetchImpl: typeof fetch = async () => new Response(sse, {
      status: 200, headers: { 'Content-Type': 'text/event-stream' },
    })
    let clock = 0
    const chunks: string[] = []
    const result = await runPlaygroundRequest(
      { ...base, stream: true, messages: [{ role: 'user', content: 'hi' }] },
      fetchImpl,
      { now: () => (clock += 10), onChunk: (piece) => chunks.push(piece) },
    )
    expect(result.status).toBe(200)
    expect(result.stream).toBe(true)
    expect(result.text).toBe('Hello')
    expect(chunks).toEqual(['Hel', 'lo'])
    expect(result.events).toHaveLength(3)
    expect(result.ttftMs).toBeGreaterThan(0)
    expect(result.totalMs).toBeGreaterThan(0)
    expect(result.tokensPerSecond).toBeGreaterThan(0)
    expect(result.usage?.raw).toEqual({ prompt_tokens: 3, completion_tokens: 2 })
    expect(result.usage?.inputTokens).toBe(3)
    expect(result.usage?.outputTokens).toBe(2)
  })

  it('keeps missing / zero usage distinct and reports no estimated Tokens/s', async () => {
    const fetchImpl: typeof fetch = async () => new Response(
      JSON.stringify({ id: 'chatcmpl-1', choices: [{ message: { content: 'ok' } }] }),
      { status: 200, headers: { 'Content-Type': 'application/json' } },
    )
    const result = await runPlaygroundRequest({ ...base, stream: false, message: 'hi' }, fetchImpl)
    expect(result.ok).toBe(true)
    expect(result.text).toBe('ok')
    expect(result.usage).toBeUndefined()
    expect(result.tokensPerSecond).toBeUndefined()
    expect(result.ttftMs).toBeUndefined()
    expect(extractUsage({ usage: { completion_tokens: 0 } })?.outputTokens).toBe(0)
    expect(extractUsage({ usage: {} })?.outputTokens).toBeNull()
    expect(extractResponseText('anthropic.messages', { content: [{ text: 'anthropic' }] })).toBe('anthropic')
  })

  it('builds protocol-specific streaming text for responses and anthropic events', async () => {
    const responsesSse = 'data: {"type":"response.output_text.delta","delta":"abc"}\n\ndata: [DONE]\n\n'
    const responses = await runPlaygroundRequest(
      { ...base, protocol: 'openai.responses', stream: true },
      async () => new Response(responsesSse, { status: 200 }),
    )
    expect(responses.text).toBe('abc')
    const anthropicSse = 'data: {"type":"content_block_delta","delta":{"text":"xyz"}}\n\ndata: [DONE]\n\n'
    const anthropic = await runPlaygroundRequest(
      { ...base, protocol: 'anthropic.messages', stream: true },
      async () => new Response(anthropicSse, { status: 200 }),
    )
    expect(anthropic.text).toBe('xyz')
    expect(vi.isMockFunction(fetch)).toBe(false)
  })
})
