import { describe, expect, it } from 'vitest'
import { apiKeyRowsFromConfig, buildPrimaryAuth, emptyForwardDraft, emptyJwtDraft, primaryAuthFromForm } from './authConfig'

describe('caller auth config', () => {
  it('maps a caller key to an identity and refuses an empty key', () => {
    const missing = buildPrimaryAuth({
      plugin: 'api-key@builtin',
      apiKeys: [{ secret: '', subject: 'alice' }],
      jwt: emptyJwtDraft(),
      forward: emptyForwardDraft(),
    })
    expect(missing.error).toMatch(/caller key/i)

    const built = buildPrimaryAuth({
      plugin: 'api-key@builtin',
      apiKeys: [{ secret: 'caller-secret', subject: 'alice' }],
      jwt: emptyJwtDraft(),
      forward: emptyForwardDraft(),
    })
    expect(built.mount).toEqual({
      active: 'api-key@builtin',
      config: { callerKeys: [{ subject: 'alice', secret: 'caller-secret' }] },
    })
  })

  it('does not read back a saved key and keeps its binding on a blank field', () => {
    const rows = apiKeyRowsFromConfig({
      header: 'Authorization',
      callerKeys: [{ id: 'key-v1', subject: 'alice', allowedModels: ['demo'] }],
    })
    expect(rows).toEqual([{
      secret: '',
      subject: 'alice',
      id: 'key-v1',
      allowedModels: ['demo'],
    }])
    const built = buildPrimaryAuth({
      plugin: 'api-key@builtin',
      apiKeys: rows,
      jwt: emptyJwtDraft(),
      forward: emptyForwardDraft(),
    }, {
      active: 'api-key@builtin',
      config: { header: 'Authorization', callerKeys: [{ id: 'key-v1', subject: 'alice' }] },
    })
    expect(built.mount?.config).toEqual({
      header: 'Authorization',
      callerKeys: [{ id: 'key-v1', subject: 'alice', allowedModels: ['demo'] }],
    })
    expect(JSON.stringify(built.mount?.config)).not.toContain('caller-secret')
  })

  it('never echoes a legacy plaintext key and sends only a new secret on rotation', () => {
    const legacy = apiKeyRowsFromConfig({ keys: { 'caller-secret': { subject: 'alice', allowedModels: ['demo'] } } })
    expect(legacy).toEqual([{
      secret: '',
      subject: 'alice',
      originalSubject: 'alice',
      binding: { subject: 'alice', allowedModels: ['demo'] },
    }])
    expect(legacy[0].secret).toBe('')

    const rotated = buildPrimaryAuth({
      plugin: 'api-key@builtin',
      apiKeys: [{
        id: 'key-v1', secret: 'new-secret', subject: 'alice', allowedModels: ['demo'],
      }],
      jwt: emptyJwtDraft(),
      forward: emptyForwardDraft(),
    })
    expect(rotated.mount?.config).toEqual({
      callerKeys: [{ id: 'key-v1', subject: 'alice', allowedModels: ['demo'], secret: 'new-secret' }],
    })
  })

  it('reads create-form fields for api-key, jwt, and anonymous', () => {
    const anonymous = new FormData()
    anonymous.set('callerAuth', 'anonymous')
    expect(primaryAuthFromForm(anonymous)).toEqual({ authMode: 'trusted' })

    const apiKey = new FormData()
    apiKey.set('callerAuth', 'plugin')
    apiKey.set('authPlugin', 'api-key@builtin')
    apiKey.set('apiKey', 'caller-secret')
    apiKey.set('apiKeySubject', 'alice')
    expect(primaryAuthFromForm(apiKey)).toMatchObject({
      authMode: 'public',
      mount: {
        active: 'api-key@builtin',
        config: { keys: { 'caller-secret': 'alice' } },
      },
    })

    const jwt = new FormData()
    jwt.set('callerAuth', 'plugin')
    jwt.set('authPlugin', 'jwt@builtin')
    jwt.set('jwtIssuer', 'https://issuer.example.test')
    jwt.set('jwtAlgorithm', 'HS256')
    jwt.set('jwtHmacSecret', 'hmac-secret')
    expect(primaryAuthFromForm(jwt).mount).toMatchObject({
      active: 'jwt@builtin',
      config: { issuer: 'https://issuer.example.test', algorithm: 'HS256', hmacSecret: 'hmac-secret' },
    })
  })
})
