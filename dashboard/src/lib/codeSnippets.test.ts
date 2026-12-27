import { describe, expect, it } from 'vitest'
import { buildConnectSnippet, buildConnectSnippets, CONNECT_TABS } from './codeSnippets'
import { CALLER_KEY_PLACEHOLDER } from './dataPlane'

describe('Quick Connect snippets', () => {
  it('renders compatible tabs with model, data-plane URL, and a key placeholder only', () => {
    const snippets = buildConnectSnippets({
      model: 'demo-model',
      baseUrl: 'http://gateway.example.test:18080/',
      operationId: 'openai.chat',
    })
    expect(snippets.map((item) => item.label)).toEqual([
      'curl', 'OpenAI Python SDK', 'OpenAI Node SDK',
    ])
    expect(CONNECT_TABS.map((tab) => tab.id)).toEqual(['curl', 'python', 'node', 'claude'])
    for (const snippet of snippets) {
      expect(snippet.code).toContain('demo-model')
      expect(snippet.code).toContain('http://gateway.example.test:18080')
      expect(snippet.code).not.toMatch(/ib-key-[a-zA-Z0-9]{6,}/)
    }
    expect(snippets[0].code).toContain('$CALLER_API_KEY')
    expect(snippets[1].code).toContain(CALLER_KEY_PLACEHOLDER)
    expect(snippets[2].code).toContain(CALLER_KEY_PLACEHOLDER)
    expect(buildConnectSnippet('claude', { model: 'claude', baseUrl: 'https://gw.test', operationId: 'anthropic.messages' })).toContain('ANTHROPIC_BASE_URL')
  })

  it('switches path and SDK shape by operationId', () => {
    expect(buildConnectSnippet('curl', {
      model: 'claude-model',
      baseUrl: 'http://gw.test:18080',
      operationId: 'anthropic.messages',
    })).toContain('/v1/messages')
    expect(buildConnectSnippet('python', {
      model: 'resp-model',
      baseUrl: 'http://gw.test:18080',
      operationId: 'openai.responses',
    })).toContain('client.responses.create')
    expect(buildConnectSnippet('node', {
      model: 'resp-model',
      baseUrl: 'http://gw.test:18080',
      operationId: 'openai.responses',
    })).toContain('client.responses.create')
  })

  it('escapes single quotes in JSON bodies', () => {
    const code = buildConnectSnippet('curl', {
      model: "demo'quote",
      baseUrl: 'http://gw.test:18080',
    })
    expect(code).toContain(`'\\''`)
  })
})

it('offers only supported examples and requests float vectors explicitly in SDKs', () => {
  const input = { baseUrl: 'https://vectors.example.test', model: 'vector', operationId: 'openai.embeddings' }
  const snippets = buildConnectSnippets(input)
  expect(snippets.map(s => s.id)).toEqual(['curl', 'python', 'node'])
  for (const { id, code } of snippets) {
    expect(code).toContain('/v1/embeddings')
    expect(code).toContain('input')
    expect(code).not.toMatch(/chat|messages|stream/)
    if (id !== 'curl') {
      expect(code).toContain('embeddings.create')
      expect(code).toMatch(/encoding_format.*float/)
    }
  }
  expect(buildConnectSnippet('claude', input)).toBe('')
  expect(buildConnectSnippets({ ...input, operationId: 'rerank.v1' })).toEqual([])
  expect(buildConnectSnippet('curl', { ...input, operationId: 'gemini.generateContent' })).toBe('')
})
