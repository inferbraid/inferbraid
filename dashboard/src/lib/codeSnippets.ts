import {
  buildCurlCommand,
  CALLER_KEY_ENV,
  CALLER_KEY_PLACEHOLDER,
  protocolFromOperation,
  protocolPath,
  type PlaygroundProtocol,
} from './dataPlane'

export type ConnectTabId = 'curl' | 'python' | 'node' | 'claude'

/** Underline-tab labels for the Quick Connect drawer. */
export const CONNECT_TABS: ReadonlyArray<{ id: ConnectTabId; label: string; language: string }> = [
  { id: 'curl', label: 'curl', language: 'bash' },
  { id: 'python', label: 'OpenAI Python SDK', language: 'python' },
  { id: 'node', label: 'OpenAI Node SDK', language: 'javascript' },
  { id: 'claude', label: 'Claude Code env', language: 'bash' },
]

export interface ConnectSnippetInput {
  /** Public model name from the ModelRoute declaration. */
  model: string
  /** Current data-plane base URL (e.g. http://127.0.0.1:18080). */
  baseUrl: string
  /** Route operationId, used to pick the protocol path and SDK shape. */
  operationId?: string
  protocol?: PlaygroundProtocol
}

export interface ConnectSnippet {
  id: ConnectTabId
  label: string
  language: string
  code: string
}

/** All snippets keep the caller API key as a placeholder — no secret is ever generated or stored. */
export function buildConnectSnippets(input: ConnectSnippetInput): ConnectSnippet[] {
  const protocol = snippetProtocol(input)
  if (!protocol) return []
  return CONNECT_TABS.flatMap(tab => {
    const code = buildConnectSnippet(tab.id, input)
    if (!code) return []
    const label = protocol === 'anthropic.messages' ? tab.label.replace('OpenAI', 'Anthropic') : tab.label
    return [{ ...tab, label, code }]
  })
}

function snippetProtocol(input: ConnectSnippetInput) {
  return input.operationId === undefined ? input.protocol ?? 'openai.chat' : protocolFromOperation(input.operationId)
}

export function buildConnectSnippet(id: ConnectTabId, input: ConnectSnippetInput): string {
  const protocol = snippetProtocol(input)
  if (!protocol || (id === 'claude' && protocol !== 'anthropic.messages')) return ''
  const baseUrl = input.baseUrl.replace(/\/$/, '')
  const model = input.model || 'YOUR_MODEL'
  const path = protocolPath(protocol)
  switch (id) {
    case 'curl':
      return buildCurlCommand({
        baseUrl,
        apiKey: CALLER_KEY_ENV,
        model,
        protocol,
        path,
        message: 'Hello',
        stream: false,
      })
    case 'python':
      return pythonSnippet(baseUrl, model, protocol, path)
    case 'node':
      return nodeSnippet(baseUrl, model, protocol, path)
    case 'claude':
      return [
        `# Point Claude Code at this InferBraid data plane (path ${path}).`,
        `export ANTHROPIC_BASE_URL="${baseUrl}"`,
        `export ANTHROPIC_AUTH_TOKEN="${CALLER_KEY_PLACEHOLDER}"`,
        `export ANTHROPIC_MODEL="${model}"`,
        `claude`,
      ].join('\n')
  }
}

function pythonSnippet(baseUrl: string, model: string, protocol: PlaygroundProtocol, path: string): string {
  if (protocol === 'openai.embeddings') {
    return [
      'from openai import OpenAI',
      `# POST ${baseUrl}${path}`,
      `client = OpenAI(base_url="${baseUrl}/v1", api_key="${CALLER_KEY_PLACEHOLDER}")`,
      `response = client.embeddings.create(model="${model}", input=["Hello"], encoding_format="float")`,
      'print(response.data[0].embedding)',
    ].join('\n')
  }
  if (protocol === 'anthropic.messages') {
    return [
      `from anthropic import Anthropic`,
      ``,
      `# Anthropic-compatible endpoint: ${baseUrl}${path}`,
      `client = Anthropic(base_url="${baseUrl}", auth_token="${CALLER_KEY_PLACEHOLDER}")`,
      `message = client.messages.create(`,
      `    model="${model}",`,
      `    max_tokens=512,`,
      `    messages=[{"role": "user", "content": "Hello"}],`,
      `)`,
      `print(message.content[0].text)`,
    ].join('\n')
  }
  if (protocol === 'openai.responses') {
    return [
      `from openai import OpenAI`,
      ``,
      `# OpenAI-compatible endpoint: ${baseUrl}${path}`,
      `client = OpenAI(base_url="${baseUrl}/v1", api_key="${CALLER_KEY_PLACEHOLDER}")`,
      `response = client.responses.create(model="${model}", input="Hello", store=False)`,
      `print(response.output_text)`,
    ].join('\n')
  }
  return [
    `from openai import OpenAI`,
    ``,
    `# OpenAI-compatible endpoint: ${baseUrl}${path}`,
    `client = OpenAI(base_url="${baseUrl}/v1", api_key="${CALLER_KEY_PLACEHOLDER}")`,
    `response = client.chat.completions.create(`,
    `    model="${model}",`,
    `    messages=[{"role": "user", "content": "Hello"}],`,
    `)`,
    `print(response.choices[0].message.content)`,
  ].join('\n')
}

function nodeSnippet(baseUrl: string, model: string, protocol: PlaygroundProtocol, path: string): string {
  if (protocol === 'openai.embeddings') {
    return [
      "import OpenAI from 'openai'",
      `// POST ${baseUrl}${path}`,
      `const client = new OpenAI({ baseURL: '${baseUrl}/v1', apiKey: '${CALLER_KEY_PLACEHOLDER}', maxRetries: 0 })`,
      `const response = await client.embeddings.create({ model: '${model}', input: ['Hello'], encoding_format: 'float' })`,
      'console.log(response.data[0].embedding)',
    ].join('\n')
  }
  if (protocol === 'anthropic.messages') {
    return [
      `import Anthropic from '@anthropic-ai/sdk'`,
      ``,
      `// Anthropic-compatible endpoint: ${baseUrl}${path}`,
      `const client = new Anthropic({ baseURL: '${baseUrl}', authToken: '${CALLER_KEY_PLACEHOLDER}', maxRetries: 0 })`,
      `const message = await client.messages.create({`,
      `  model: '${model}',`,
      `  max_tokens: 512,`,
      `  messages: [{ role: 'user', content: 'Hello' }],`,
      `})`,
      `console.log(message.content[0].text)`,
    ].join('\n')
  }
  if (protocol === 'openai.responses') {
    return [
      `import OpenAI from 'openai'`,
      ``,
      `// OpenAI-compatible endpoint: ${baseUrl}${path}`,
      `const client = new OpenAI({ baseURL: '${baseUrl}/v1', apiKey: '${CALLER_KEY_PLACEHOLDER}', maxRetries: 0 })`,
      `const response = await client.responses.create({ model: '${model}', input: 'Hello', store: false })`,
      `console.log(response.output_text)`,
    ].join('\n')
  }
  return [
    `import OpenAI from 'openai'`,
    ``,
    `// OpenAI-compatible endpoint: ${baseUrl}${path}`,
    `const client = new OpenAI({ baseURL: '${baseUrl}/v1', apiKey: '${CALLER_KEY_PLACEHOLDER}', maxRetries: 0 })`,
    `// npm install --save-exact openai@6.15.0`,
    `const { data, response } = await client.chat.completions.create({`,
    `  model: '${model}',`,
    `  messages: [{ role: 'user', content: 'Hello' }],`,
    `})`,
    `  .withResponse()`,
    `console.log(response.headers.get('x-request-id'), data.choices[0].message.content)`,
  ].join('\n')
}
