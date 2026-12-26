import { ConfigPrecisionError } from './configJson'
import { AdminAPIError } from '../api/client'
import { ErrorCodes } from '../api/types'
import { denied, expired, unknownSupport, unsupported } from './capabilities'

export { denied }

export function queryFailure(error: unknown): string {
  if (error instanceof ConfigPrecisionError) return error.message
  if (error instanceof AdminAPIError) {
    if (error.code === 'expired') return expired
    if (error.status === 501) return unsupported
    if (error.status === 401 || error.status === 403 ||
        error.code === ErrorCodes.Forbidden || error.code === ErrorCodes.Unauthorized) return denied
    if (error.status === 404 || error.status === 405 || error.code === ErrorCodes.NotFound) {
      return unknownSupport
    }
    return 'Query unavailable. Retry or contact your administrator.'
  }
  return 'Query failed. Check the connection and retry.'
}
