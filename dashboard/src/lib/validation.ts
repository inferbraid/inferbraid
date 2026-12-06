import type { BackendPoolSpec, CredentialWrite, Endpoint, EntrySpec, Issue } from '../api/types'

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

export function validateEndpointAddress(address: string, kind: string): FieldError[] {
  const value = address.trim()
  if (!value || /\\/.test(value) || !/^https?:\/\//iu.test(value)) {
    return [{ field: 'address', message: 'Enter an absolute HTTP or HTTPS endpoint URL.' }]
  }
  let parsed: URL
  try {
    parsed = new URL(value)
  } catch {
    return [{ field: 'address', message: 'Enter an absolute HTTP or HTTPS endpoint URL.' }]
  }
  if (!['http:', 'https:'].includes(parsed.protocol) || !parsed.hostname ||
      parsed.username || parsed.password || parsed.search || parsed.hash) {
    return [{
      field: 'address',
      message: 'Use an HTTP or HTTPS endpoint URL without credentials, a query, or a fragment.',
    }]
  }
  if (kind === 'external' && parsed.protocol !== 'https:') {
    return [{ field: 'address', message: 'External pools require an absolute HTTPS endpoint.' }]
  }
  return []
}

export function validateEndpoints(kind: string, endpoints: Endpoint[] | undefined): FieldError[] {
  const errors: FieldError[] = []
  const seen = new Set<string>()
  for (const [index, endpoint] of (endpoints ?? []).entries()) {
    if (!endpoint.id.trim()) {
      errors.push({ field: `staticEndpoints[${index}].id`, message: 'Endpoint ID is required.' })
    } else if (seen.has(endpoint.id)) {
      errors.push({ field: `staticEndpoints[${index}].id`, message: `Endpoint ID ${endpoint.id} is duplicated.` })
    }
    seen.add(endpoint.id)
    for (const error of validateEndpointAddress(endpoint.address, kind)) {
      errors.push({ field: `staticEndpoints[${index}].address`, message: error.message })
    }
  }
  return errors
}

export function validateBackendPoolSpec(spec: Partial<BackendPoolSpec>): FieldError[] {
  const errors: FieldError[] = []
  if (spec.kind !== 'self_hosted' && spec.kind !== 'external') {
    errors.push({ field: 'kind', message: 'kind must be self_hosted or external.' })
  }
  errors.push(...validateEndpoints(spec.kind ?? '', spec.staticEndpoints))
  const pipeline = spec.l2Pipeline
  if (spec.kind === 'external' && pipeline) {
    const stages = ['filter', 'score', 'pick', 'postSchedule'] as const
    if (stages.some((stage) => (pipeline[stage]?.length ?? 0) > 0)) {
      errors.push({ field: 'l2Pipeline', message: 'External pools cannot configure L2 stages.' })
    }
  }
  if ((pipeline?.pick?.length ?? 0) > 1) {
    errors.push({ field: 'l2Pipeline.pick', message: 'Only one final picker is allowed.' })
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

// Status-only issues describe rollout progress; they are not declaration
// validation failures and must not suppress convergence messaging.
const informationalIssueCodes = new Set([
  'member_not_prepared',
  'member_not_applied',
  'not_converged',
  'pending_confirmation',
])

/** Preview responses must not unlock Publish while any validation issue is present. */
export function blockingIssues(issues: Issue[] | null | undefined): Issue[] {
  return (issues ?? []).filter((issue) => Boolean(issue.code) && !informationalIssueCodes.has(issue.code))
}

export function formatIssues(issues: Issue[] | undefined): string[] {
  if (!issues?.length) return []
  return issues.map((issue) => {
    const loc = [issue.resource, issue.fieldPath, issue.stage].filter(Boolean).join(' · ')
    return loc ? `${issue.code}: ${issue.message} (${loc})` : `${issue.code}: ${issue.message}`
  })
}
