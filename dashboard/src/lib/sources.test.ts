import { describe, expect, it } from 'vitest'
import { CRD_DELETE_WARNING, deleteConfirmationMessage, isCrdSource, sourceLabel } from './sources'

describe('source and delete messaging', () => {
  it('labels CRD sources', () => {
    expect(isCrdSource({ kind: 'crd', externalId: 'k8s:ns/name' })).toBe(true)
    expect(sourceLabel({ kind: 'crd', externalId: 'k8s:ns/name' })).toContain('CRD')
    expect(sourceLabel({ kind: 'api' })).toBe('API')
  })

  it('warns that CRD mirrors will be re-reconciled', () => {
    const msg = deleteConfirmationMessage(
      { kind: 'crd', externalId: 'k8s:default/gpu-pool' },
      'default/gpu-pool',
    )
    expect(msg).toContain(CRD_DELETE_WARNING)
    expect(msg).toMatch(/re-reconcile/i)
  })

  it('uses a simpler message for API-sourced deletes', () => {
    const msg = deleteConfirmationMessage({ kind: 'api' }, 'default/chat')
    expect(msg).not.toContain(CRD_DELETE_WARNING)
    expect(msg).toMatch(/API-sourced/)
  })
})
