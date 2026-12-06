const SENSITIVE_KEYS = /^(material|secret|password|token|api[_-]?key|authorization)$/i

/**
 * Secrets must never be written to browser persistent storage.
 * Callers keep material in React state (memory) only for the active form.
 */
export function assertNoSecretPersistence(storage: Storage = localStorage): void {
  for (let i = 0; i < storage.length; i += 1) {
    const key = storage.key(i)
    if (!key) continue
    if (SENSITIVE_KEYS.test(key)) {
      throw new Error(`forbidden secret key in storage: ${key}`)
    }
    const value = storage.getItem(key) ?? ''
    if (looksLikeSecretPayload(value)) {
      throw new Error(`forbidden secret payload in storage key: ${key}`)
    }
  }
}

export function looksLikeSecretPayload(value: string): boolean {
  try {
    const parsed: unknown = JSON.parse(value)
    if (!parsed || typeof parsed !== 'object') return false
    return Object.keys(parsed as Record<string, unknown>).some((k) => SENSITIVE_KEYS.test(k))
  } catch {
    return false
  }
}

/** Redact values that must never be echoed in UI after a successful write. */
export function redactSecretEcho(value: string | undefined): string {
  if (!value) return ''
  return ''
}

export function isRedactedMetadataValue(value: string): boolean {
  return value === '[redacted]' || value === '***' || value.toLowerCase() === 'redacted'
}

/** Session token holder — memory only. */
export class SessionTokenStore {
  private token: string | undefined

  set(token: string | undefined): void {
    this.token = token || undefined
  }

  get(): string | undefined {
    return this.token
  }

  clear(): void {
    this.token = undefined
  }
}
