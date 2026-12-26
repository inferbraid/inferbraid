// ES2023 TypeScript libraries do not yet declare the JSON source-text APIs.
const json = JSON as JSON & {
  rawJSON?: (source: string) => object
  isRawJSON?: (value: unknown) => boolean
}

export class ConfigPrecisionError extends Error {
  constructor() {
    super('Editing blocked. This browser cannot preserve the exact JSON number. Use a browser with JSON source text support.')
  }
}

export function isRawNumber(value: unknown): boolean {
  return json.isRawJSON?.(value) === true
}

const hasSource = JSON.parse('1', (_key, _value, context?: { source?: string }) => context?.source) === '1'

/** Keep opaque numbers as JSON numeric tokens through every stringify, including hidden form fields. */
export function parseConfigJson(text: string): unknown {
  if (!hasSource || !json.rawJSON || !json.isRawJSON) {
    // Older engines have no original token in the reviver. Skip quoted strings
    // (including escaped quotes) and reject numbers that would change on save.
    for (const [token] of text.matchAll(/"(?:[^"\\]|\\.)*"|-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?/g)) {
      if (!token.startsWith('"') && JSON.stringify(Number(token)) !== token) throw new ConfigPrecisionError()
    }
    return JSON.parse(text)
  }
  const raw = json.rawJSON
  return JSON.parse(text, (_key, value: unknown, context?: { source?: string }) => {
    if (typeof value !== 'number') return value
    const source = context?.source
    if (!source) throw new ConfigPrecisionError()
    return JSON.stringify(value) === source ? value : raw(source)
  })
}
