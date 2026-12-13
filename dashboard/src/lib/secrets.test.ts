import { afterEach, describe, expect, it } from 'vitest'
import {
  SessionTokenStore,
  assertNoSecretPersistence,
  looksLikeSecretPayload,
  redactSecretEcho,
} from './secrets'

describe('secret redaction and persistence', () => {
  afterEach(() => {
    localStorage.clear()
    sessionStorage.clear()
  })

  it('never echoes secret material after write', () => {
    expect(redactSecretEcho('super-secret-key')).toBe('')
  })

  it('detects secret-shaped payloads', () => {
    expect(looksLikeSecretPayload(JSON.stringify({ material: 'abc' }))).toBe(true)
    expect(looksLikeSecretPayload(JSON.stringify({ host: 'api.example.com' }))).toBe(false)
  })

  it('rejects secrets written to browser storage', () => {
    localStorage.setItem('material', 'raw-secret')
    expect(() => assertNoSecretPersistence(localStorage)).toThrow(/forbidden secret key/)
  })

  it('allows only the two non-sensitive UI preference keys', () => {
    localStorage.setItem('inferbraid.ui.locale', 'zh-CN')
    localStorage.setItem('inferbraid.ui.theme', 'dark')
    expect(() => assertNoSecretPersistence(localStorage)).not.toThrow()

    localStorage.setItem('token', 'fake-token')
    expect(() => assertNoSecretPersistence(localStorage)).toThrow(/forbidden secret key/)
    localStorage.removeItem('token')
    // A token-shaped payload under a namespaced key is still rejected by the guard.
    localStorage.setItem('inferbraid.admin.token', JSON.stringify({ token: 'fake-token' }))
    expect(() => assertNoSecretPersistence(localStorage)).toThrow(/forbidden secret payload/)
  })

  it('keeps session tokens in memory only', () => {
    const store = new SessionTokenStore()
    store.set('tok-1')
    expect(store.get()).toBe('tok-1')
    expect(localStorage.length).toBe(0)
    expect(sessionStorage.length).toBe(0)
    store.clear()
    expect(store.get()).toBeUndefined()
  })
})
