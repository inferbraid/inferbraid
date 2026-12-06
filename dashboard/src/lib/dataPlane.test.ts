import { afterEach, describe, expect, it, vi } from 'vitest'
import { defaultDataBaseUrl, tryChatCompletion } from './dataPlane'

describe('data plane helpers', () => {
  afterEach(() => vi.unstubAllGlobals())

  it('prefers VITE_DATA_BASE_URL and strips a trailing slash', () => {
    vi.stubGlobal('window', {
      location: { protocol: 'http:', hostname: '192.0.2.10', port: '9090' },
    })
    expect(defaultDataBaseUrl({ VITE_DATA_BASE_URL: 'http://gateway.example.test:18080/' }))
      .toBe('http://gateway.example.test:18080')
  })

  it.each([
    ['9090', '8080'],
    ['19090', '18080'],
    ['5173', '18080'],
    ['', '18080'],
  ])('maps dashboard port %j to data port %s on the same host', (port, dataPort) => {
    vi.stubGlobal('window', {
      location: { protocol: 'http:', hostname: '192.0.2.10', port },
    })
    expect(defaultDataBaseUrl({})).toBe(`http://192.0.2.10:${dataPort}`)
  })

  it('keeps the loopback fallback without a browser', () => {
    vi.stubGlobal('window', undefined)
    expect(defaultDataBaseUrl({})).toBe('http://127.0.0.1:18080')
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
