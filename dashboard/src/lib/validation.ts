import type { CredentialWrite, EntrySpec, Issue } from '../api/types'

export interface FieldError {
  field: string
  message: string
}

export function validateEntrySpec(spec: Partial<EntrySpec>): FieldError[] {
  const errors: FieldError[] = []
  if (!spec.releaseGroup?.trim()) {
    errors.push({ field: 'releaseGroup', message: 'releaseGroup is required' })
  }
  if (!spec.listener?.trim()) {
    errors.push({ field: 'listener', message: 'listener is required' })
  }
  if (!spec.host?.trim()) {
    errors.push({ field: 'host', message: 'host is required' })
  }
  if (!spec.pathPrefix?.trim()) {
    errors.push({ field: 'pathPrefix', message: 'pathPrefix is required' })
  } else if (!spec.pathPrefix.startsWith('/')) {
    errors.push({ field: 'pathPrefix', message: 'pathPrefix must start with /' })
  }
  if (!spec.matchMode?.trim()) {
    errors.push({ field: 'matchMode', message: 'matchMode is required' })
  }
  if (!spec.protocol?.active?.trim()) {
    errors.push({ field: 'protocol.active', message: 'protocol.active is required' })
  }
  return errors
}

export function validateCredentialWrite(write: Partial<CredentialWrite>): FieldError[] {
  const errors: FieldError[] = []
  if (!write.material || write.material.length === 0) {
    errors.push({ field: 'material', message: 'material is required and write-only' })
  }
  return errors
}

export function validateReleaseRequest(input: {
  requestId?: string
  releaseGroup?: string
  baseRevision?: string
}): FieldError[] {
  const errors: FieldError[] = []
  if (!input.requestId?.trim()) {
    errors.push({ field: 'requestId', message: 'requestId is required for idempotent publish' })
  }
  if (!input.releaseGroup?.trim()) {
    errors.push({ field: 'releaseGroup', message: 'releaseGroup is required' })
  }
  // An empty revision is the Admin CAS base before the first release.
  if (input.baseRevision === undefined || (input.baseRevision !== '' && !input.baseRevision.trim())) {
    errors.push({ field: 'baseRevision', message: 'baseRevision is required' })
  }
  return errors
}

export function formatIssues(issues: Issue[] | undefined): string[] {
  if (!issues?.length) return []
  return issues.map((issue) => {
    const loc = [issue.resource, issue.fieldPath, issue.stage].filter(Boolean).join(' · ')
    return loc ? `${issue.code}: ${issue.message} (${loc})` : `${issue.code}: ${issue.message}`
  })
}
