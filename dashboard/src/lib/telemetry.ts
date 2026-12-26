/**
 * Pure helpers for telemetry views: time windows, bucket sizing, redacted-field
 * formatting, and deep links into Request Logs. No storage or network access.
 */
import type {
  TelemetryAttemptFailure,
  TelemetryTimeseriesPoint,
  TelemetryTopEntry,
} from '../api/types'

export const TELEMETRY_WINDOWS = ['1h', '6h', '24h', '7d', '30d'] as const
export type TelemetryWindow = (typeof TELEMETRY_WINDOWS)[number]

export const WINDOW_LABELS: Record<TelemetryWindow, string> = {
  '1h': '1h',
  '6h': '6h',
  '24h': '24h',
  '7d': '7d',
  '30d': '30d',
}

const MINUTE = 60_000
const DAY = 24 * 60 * MINUTE

export function isTelemetryWindow(value: string): value is TelemetryWindow {
  return (TELEMETRY_WINDOWS as readonly string[]).includes(value)
}

export function windowDurationMs(window: TelemetryWindow): number {
  switch (window) {
    case '1h': return 60 * MINUTE
    case '6h': return 6 * 60 * MINUTE
    case '24h': return DAY
    case '7d': return 7 * DAY
    case '30d': return 30 * DAY
  }
}

export interface WindowBounds {
  fromMs: number
  toMs: number
  from: string
  to: string
}

/** RFC3339 bounds for the Admin telemetry query parameters. */
export function windowBounds(window: TelemetryWindow, now = Date.now()): WindowBounds {
  const toMs = now
  const fromMs = now - windowDurationMs(window)
  return {
    fromMs,
    toMs,
    from: new Date(fromMs).toISOString(),
    to: new Date(toMs).toISOString(),
  }
}

/** Automatic time-series bucket size, matching the Admin rollup buckets. */
export function bucketMs(window: TelemetryWindow): number {
  switch (window) {
    case '1h': return MINUTE
    case '6h': return 5 * MINUTE
    case '24h': return 15 * MINUTE
    case '7d':
    case '30d': return DAY
  }
}

/** Percentiles are exact only for windows of 24h or less. */
export function windowAllowsPercentiles(window: TelemetryWindow): boolean {
  return windowDurationMs(window) <= DAY
}

export function timeseriesTsMs(point: TelemetryTimeseriesPoint): number {
  if (typeof point.ts === 'number') return point.ts
  const parsed = Date.parse(point.ts)
  return Number.isFinite(parsed) ? parsed : 0
}

export function topEntryName(entry: TelemetryTopEntry): string {
  return entry.key ?? entry.name ?? entry.routeKey ?? entry.subject ?? entry.poolId ?? '—'
}

export function formatCount(value?: number | null): string {
  if (value == null || !Number.isFinite(value)) return '—'
  if (Math.abs(value) < 1000) return String(value)
  if (Math.abs(value) < 1_000_000) return `${(value / 1000).toFixed(value % 1000 === 0 ? 0 : 1)}k`
  return `${(value / 1_000_000).toFixed(1)}M`
}

export function formatTokens(value?: number | null): string {
  return formatCount(value)
}

/** Preserves the 0 / missing / not-applicable distinction used by authoritative usage. */
export function formatTokenField(value?: number | null): string {
  return value == null ? '-' : String(value)
}

export function formatDuration(ms?: number | null): string {
  if (ms == null || !Number.isFinite(ms)) return '—'
  if (ms < 1000) return `${Math.round(ms)} ms`
  if (ms < 60_000) return `${(ms / 1000).toFixed(2)} s`
  return `${(ms / 60_000).toFixed(1)} min`
}

export function formatPercent(numerator?: number | null, denominator?: number | null): string {
  if (!numerator || !denominator || denominator <= 0) return '—'
  return `${((numerator / denominator) * 100).toFixed(1)}%`
}

export function formatTimestamp(ms?: number | null): string {
  if (!ms) return '—'
  return new Date(ms).toISOString().replace('T', ' ').slice(0, 19)
}

export function formatBucketLabel(ms: number, window: TelemetryWindow): string {
  const date = new Date(ms)
  const iso = date.toISOString()
  return window === '7d' || window === '30d'
    ? iso.slice(0, 10)
    : `${iso.slice(5, 10)} ${iso.slice(11, 16)}`
}

export function statusClassOf(statusCode?: number): '2xx' | '4xx' | '5xx' | undefined {
  if (!statusCode) return undefined
  if (statusCode >= 200 && statusCode < 300) return '2xx'
  if (statusCode >= 400 && statusCode < 500) return '4xx'
  if (statusCode >= 500 && statusCode < 600) return '5xx'
  return undefined
}

export type LogsFilterField = 'routeKey' | 'poolId' | 'subject'

export interface LogsDeepLinkFilter {
  releaseGroup?: string
  routeKey?: string
  poolId?: string
  subject?: string
  namespace?: string
}

/** Deep-link filter passed to onOpenView('logs', …) from Top-N bars and drawers. */
export function logsDeepLinkFilter(field: LogsFilterField, value: string): LogsDeepLinkFilter {
  const trimmed = value.trim()
  if (!trimmed) return {}
  return { [field]: trimmed }
}

/** Hash form of the same deep link, for callers that build URLs directly. */
export function formatLogsDeepLink(filter?: LogsDeepLinkFilter): string {
  const params = new URLSearchParams()
  if (filter?.releaseGroup) params.set('releaseGroup', filter.releaseGroup)
  if (filter?.routeKey) params.set('routeKey', filter.routeKey)
  if (filter?.poolId) params.set('poolId', filter.poolId)
  if (filter?.subject) params.set('subject', filter.subject)
  if (filter?.namespace) params.set('namespace', filter.namespace)
  const qs = params.toString()
  return qs ? `#/logs?${qs}` : '#/logs'
}

export const USAGE_AVAILABILITY_LABELS: Record<string, string> = {
  reported: 'reported',
  partial: 'partial',
  missing: 'missing',
  not_applicable: 'not applicable',
}

/** Authoritative usage is upstream-reported only; estimates are never billed. */
export const USAGE_AVAILABILITY_TITLES: Record<string, string> = {
  reported: 'Upstream reported authoritative token counts.',
  partial: 'Upstream reported partial usage; missing fields are not estimated.',
  missing: 'Upstream did not report usage; no token estimate is recorded.',
  not_applicable: 'Usage is not applicable for this operation.',
}

export function usageAvailabilityLabel(availability?: string): string {
  return USAGE_AVAILABILITY_LABELS[availability ?? ''] ?? (availability || 'missing')
}

export function usageAvailabilityTitle(availability?: string): string {
  return USAGE_AVAILABILITY_TITLES[availability ?? '']
    ?? 'Usage availability was not reported; no token estimate is recorded.'
}

export function isUsageUnavailable(availability?: string): boolean {
  return availability === 'missing' || availability === 'not_applicable' || !availability
}

/** attemptFailures is a bounded compact JSON array, never raw errors, URLs, or headers. */
export function parseAttemptFailures(raw?: string): TelemetryAttemptFailure[] {
  if (!raw) return []
  let parsed: unknown
  try {
    parsed = JSON.parse(raw)
  } catch {
    return []
  }
  if (!Array.isArray(parsed)) return []
  return parsed
    .filter((item): item is Record<string, unknown> => Boolean(item) && typeof item === 'object')
    .map((item) => ({
      poolId: typeof item.poolId === 'string' ? item.poolId : undefined,
      failureKind: typeof item.failureKind === 'string' ? item.failureKind : undefined,
    }))
    .filter((item) => item.poolId || item.failureKind)
}

export function attemptFailureKinds(failures: TelemetryAttemptFailure[]): string[] {
  return Array.from(new Set(failures.map((item) => item.failureKind).filter(Boolean))) as string[]
}
