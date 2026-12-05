import { describe, expect, it } from 'vitest'
import { defaultDataBaseUrl, tryChatCompletion } from './dataPlane'

describe('data plane helpers', () => {
  it('prefers VITE_DATA_BASE_URL and strips a trailing slash', () => {
    expect(defaultDataBaseUrl({ VITE_DATA_BASE_URL: 'http://gateway.example.test:18080/' }))
      .toBe('http://gateway.example.test:18080')
  })

  it('maps admin port 19090 to data port 18080 on the same host', () => {
    const original = globalThis.window
    Object.defineProperty(globalThis, 'window', {
      configurable: true,
      value: { location: { protocol: 'http:', hostname: '192.0.2.10', port: '19090' } },
    })
    expect(defaultDataBaseUrl({})).toBe('http://192.0.2.10:18080')
    Object.defineProperty(globalThis, 'window', { configurable: true, value: original })
  })

  it('posts a chat completion and reports latency', async () => {
    let seenUrl = ''
    let seenAuth = ''
    const fetchImpl: typeof fetch = async (input, init) => {
      seenUrl = String(input)
      const headers = new Headers(init?.headers)
      seenAuth = headers.get('Authorization') ?? ''
      return new Response(JSON.stringify({ id: 'chatcmpl-1' }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })
    }
    const result = await tryChatCompletion({
      baseUrl: 'http://127.0.0.1:18080',
      apiKey: 'ib-test',
      model: 'Qwen3.5-9B',
      message: 'hi',
    }, fetchImpl)
    expect(result.ok).toBe(true)
    expect(result.status).toBe(200)
    expect(result.body).toEqual({ id: 'chatcmpl-1' })
    expect(seenUrl).toBe('http://127.0.0.1:18080/v1/chat/completions')
    expect(seenAuth).toBe('Bearer ib-test')
  })
})
