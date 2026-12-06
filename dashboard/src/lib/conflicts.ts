import { AdminAPIError } from '../api/client'
import { ErrorCodes } from '../api/types'

export interface ConflictState<T> {
  /** User input retained after a failed save — never auto-overwritten. */
  draft: T
  serverRevision?: string
  message: string
  code: string
}

/**
 * On 409/412 conflicts, keep the caller's draft and surface the server revision.
 * Do not reload the form from the server automatically.
 */
export function retainDraftOnConflict<T>(
  draft: T,
  err: unknown,
  serverRevision?: string,
): ConflictState<T> | null {
  if (!(err instanceof AdminAPIError)) return null
  if (
    err.code !== ErrorCodes.Conflict &&
    err.code !== ErrorCodes.PreconditionMismatch &&
    err.status !== 409 &&
    err.status !== 412
  ) {
    return null
  }
  return {
    draft,
    serverRevision,
    message: err.message,
    code: err.code,
  }
}

export function isUnauthorized(err: unknown): boolean {
  return (
    err instanceof AdminAPIError &&
    (err.code === ErrorCodes.Unauthorized ||
      err.code === ErrorCodes.Forbidden ||
      err.status === 401 ||
      err.status === 403)
  )
}
