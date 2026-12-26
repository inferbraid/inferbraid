import { observationStatus } from '../i18n/observationStatus'
import type { Locale } from '../i18n'

export interface Feature {
  actions: string[]
  namespaces: string[]
  releaseGroups: string[]
  allNamespaces: boolean
  allReleaseGroups: boolean
  filters: string[]
  supported: boolean | null
  enabled: boolean | null
  applied: boolean | null
  queryable: boolean | null
  sourceVersion: string | null
  coverage: string | null
  watermark: string | null
  dropped: number | null
  reason: string | null
}

export interface Capabilities {
  asOf: string
  expiresAt: string
  features: Record<string, Feature>
}

export const telemetryActions = {
  'telemetry.overview': 'telemetry.read',
  'telemetry.executions': 'telemetry.logs.read',
  'telemetry.logs': 'telemetry.logs.read',
  'telemetry.callerKeyStats': 'telemetry.caller-keys.read',
  'observer.export': 'telemetry.export',
}

export type TelemetryKey = Exclude<keyof typeof telemetryActions, 'observer.export'>
export const denied = 'Access denied. Request permission from your administrator.'
export const unknownSupport = 'Support unknown. Check the Admin version and endpoint.'
export const unsupported = 'This feature is unsupported. Check the Admin version.'
export const expired = 'Access information has expired. Refresh permissions before continuing.'

export function current(view: Capabilities) {
  const start = Date.parse(view?.asOf)
  const end = Date.parse(view?.expiresAt)
  return Number.isFinite(start) && start <= Date.now() + 5000 && start < end && end > Date.now() && Boolean(view?.features) &&
    typeof view.features === 'object' && !Array.isArray(view.features) &&
    Object.values(view.features).every((item) => item && typeof item === 'object')
}

function contains(all: boolean, allowed: string[], value?: string) {
  return all === true || Boolean(value && Array.isArray(allowed) && allowed.includes(value))
}

export function allowed(view: Capabilities, key: string, namespace?: string, group?: string) {
  const item = view.features[key]
  const action = telemetryActions[key as keyof typeof telemetryActions] ?? key
  return current(view) && Array.isArray(item?.actions) && item.actions.includes(action) &&
    contains(item.allNamespaces, item.namespaces, namespace) && contains(item.allReleaseGroups, item.releaseGroups, group)
}

export function actionIssue(view: Capabilities, key: string, namespace?: string, group?: string): string | undefined {
  if (!current(view)) return expired
  if (!allowed(view, key, namespace, group)) return denied
  const feature = view.features[key]
  if (feature.supported === false) return unsupported
  if (feature.supported !== true) return unknownSupport
}

// These read endpoints apply the grant on the server. A grant for any scope
// permits opening the view, never an unscoped mutation or telemetry lookup.
export function scopedReadIssue(view: Capabilities, key: string, namespace?: string, group?: string) {
  const feature = view.features[key]
  return actionIssue(view, key, namespace || feature?.namespaces?.[0], group || feature?.releaseGroups?.[0])
}

// An unchanged lease may be renewed without discarding unsaved form edits.
export function grantKey(view: Capabilities) {
  return JSON.stringify(Object.keys(view.features).sort().map((key) => {
    const item = view.features[key]
    return [key, item.actions, item.allNamespaces, item.namespaces, item.allReleaseGroups, item.releaseGroups,
      item.supported, item.enabled, item.applied, item.queryable, item.filters, item.sourceVersion]
  }))
}

export const unsupportedFilter = 'This filter is unavailable. Check the selected scope and Admin version.'

export function telemetryState(view: Capabilities, key: TelemetryKey, scope: {
  namespace?: string; releaseGroup?: string
}, filters: string[] = [], locale: Locale = 'en'): { issue?: string; note?: string; source?: string; complete?: boolean } {
  const { namespace, releaseGroup } = scope
  const problem = actionIssue(view, key, namespace, releaseGroup)
  if (problem) return { issue: problem }
  const feature = view.features[key]
  const copy = observationStatus[locale]
  if (feature.enabled === false) {
    const external = view.features['observer.export']
    const exporting = !actionIssue(view, 'observer.export', namespace, releaseGroup) &&
      external.enabled === true && external.applied === true
    const guidance = !actionIssue(view, 'releases.create', namespace, releaseGroup)
      ? copy.settings : copy.contact
    return { issue: copy.off + (exporting ? copy.exportOnly : guidance) }
  }
  if (feature.enabled !== true) return { issue: copy.collectionUnknown }
  if (feature.applied === false) return { issue: copy.unapplied }
  if (feature.queryable !== true) return { issue: feature.queryable === false ? copy.unavailable : copy.queryUnknown }
  const required = [...(key === 'telemetry.callerKeyStats' ? [] : ['from', 'to']), ...filters, ...(namespace ? ['namespace'] : []), ...(releaseGroup ? ['releaseGroup'] : [])]
  if (required.some((field) => !Array.isArray(feature.filters) || !feature.filters.includes(field))) {
    return { issue: unsupportedFilter }
  }
  const notes: string[] = []
  if (feature.applied !== true) notes.push(copy.unconfirmed)
  if (feature.reason === 'expired' || feature.coverage === 'expired') notes.push(copy.expiredEvidence)
  if (feature.reason === 'delayed' || feature.coverage === 'delayed') notes.push(copy.delayed)
  if (feature.coverage === 'partial') notes.push(copy.partial)
  else if (feature.coverage !== 'complete') notes.push(copy.unknownCoverage)
  if (typeof feature.dropped === 'number' && feature.dropped > 0) notes.push(copy.dropped(feature.dropped))
  if (feature.watermark && Number.isFinite(Date.parse(feature.watermark))) {
    notes.push(copy.through(new Date(feature.watermark).toISOString()))
  }
  const complete = feature.coverage === 'complete' && feature.dropped === 0 && feature.reason !== 'delayed' && feature.reason !== 'expired'
  return { note: notes.join(' '), complete, source: feature.sourceVersion ?? undefined }
}
