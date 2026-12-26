import { ConfigPrecisionError } from './configJson'
import { AdminAPIError } from '../api/client'
import { ErrorCodes, type TelemetryStatus } from '../api/types'

export const denied = 'Access denied. Request permission from your administrator.'
export const disabled = 'Built-in request telemetry is off (telemetry_disabled). Request volume is unknown. Contact your administrator. External exports do not supply this query.'

export function queryFailure(error: unknown): string {
  if (error instanceof ConfigPrecisionError) return error.message
  if (error instanceof AdminAPIError) {
    if (error.status === 401 || error.status === 403 ||
        error.code === ErrorCodes.Forbidden || error.code === ErrorCodes.Unauthorized) return denied
    if (error.status === 404 || error.status === 405 || error.code === ErrorCodes.NotFound) {
      return 'Support unknown. Check the Admin version and endpoint.'
    }
    return 'Query unavailable. Retry or contact your administrator.'
  }
  return 'Query failed. Check the connection and retry.'
}

export function telemetryIssue(status: TelemetryStatus): string | undefined {
  if (status.enabled === true) return
  return status.enabled === false && status.reason === 'telemetry_disabled'
    ? disabled : 'Telemetry state unknown. Check the Admin version and data source.'
}
