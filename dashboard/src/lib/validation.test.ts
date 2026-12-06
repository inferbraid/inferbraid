import { describe, expect, it } from 'vitest'
import { formatIssues, validateCredentialWrite, validateEntrySpec, validateReleaseRequest } from './validation'

describe('form validation', () => {
  it('rejects incomplete entry specs', () => {
    const errors = validateEntrySpec({
      releaseGroup: '',
      listener: 'http',
      host: '',
      pathPrefix: 'v1',
      matchMode: 'prefix',
      protocol: { active: '' },
    })
    expect(errors.map((e) => e.field).sort()).toEqual([
      'host',
      'pathPrefix',
      'protocol.active',
      'releaseGroup',
    ])
  })

  it('accepts a minimal valid entry spec', () => {
    expect(
      validateEntrySpec({
        releaseGroup: 'default',
        listener: 'http',
        host: 'api.example.com',
        pathPrefix: '/v1',
        matchMode: 'prefix',
        protocol: { active: 'openai-chat@builtin' },
      }),
    ).toEqual([])
  })

  it('requires credential material', () => {
    expect(validateCredentialWrite({})).toEqual([
      { field: 'material', message: 'material is required and write-only' },
    ])
  })

  it('requires publish identity fields', () => {
    expect(validateReleaseRequest({}).map((e) => e.field).sort()).toEqual([
      'baseRevision',
      'releaseGroup',
      'requestId',
    ])
  })

  it('formats readable failure reasons', () => {
    expect(
      formatIssues([
        {
          code: 'dependency_unsatisfied',
          fieldPath: 'spec.protocol.active',
          message: 'plugin missing',
        },
      ]),
    ).toEqual(['dependency_unsatisfied: plugin missing (spec.protocol.active)'])
  })
})
