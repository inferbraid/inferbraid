import { issueText } from '../i18n/observationIssues'
import { useI18n } from '../i18n'
import { observeCopy, usageTitleFor } from '../i18n/observe'
import { useCallback, useLayoutEffect, useRef, useState } from 'react'
import { LoaderCircle, RefreshCw } from 'lucide-react'
import type { AdminClient } from '../api/client'
import type { TelemetryRequestLog } from '../api/types'
import type { LogsHashFilter } from '../lib/hashRoute'
import { queryFailure } from '../lib/availability'
import { current, denied, expired, telemetryState, unsupportedFilter } from '../lib/capabilities'
import { RequestLogDrawer } from '../components/RequestLogDrawer'
import {
  TELEMETRY_WINDOWS,
  WINDOW_LABELS,
  formatDuration,
  formatTimestamp,
  formatTokenField,
  isUsageUnavailable,
  windowBounds,
  isTelemetryWindow,
  windowDurationMs,
} from '../lib/telemetry'

export interface LogsPageProps {
  client: AdminClient
  /** Shared namespace context; kept in sync with Overview through App/hash route. */
  namespace?: string
  /** Applied namespace change, mirrored by App into the hash route. */
  onNamespaceChange?: (value: string) => void
  onApplyFilters?: (filters: LogsHashFilter) => void
  initialFilter?: LogsHashFilter
}

type Filters = Required<Omit<LogsHashFilter, 'window'>> & { window?: string }

const OPERATIONS = ['openai.chat', 'openai.responses', 'openai.embeddings', 'openai.models',
  'anthropic.messages', 'gemini.generateContent', 'rerank.v1']
const STATUS_CLASSES = ['2xx', '4xx', '5xx']

// Date.parse normalizes impossible calendar dates and loses sub-millisecond precision.
function timestampNs(raw: string) {
  const match = /^(\d{4}-\d{2}-\d{2})T([01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.(\d+))?(?:Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/.exec(raw)
  const ms = Date.parse(raw.replace(/\.\d+/, ''))
  if (!match || !Number.isFinite(ms) || new Date(match[1]).toISOString().slice(0, 10) !== match[1]) return
  const fraction = (match[3] ?? '').padEnd(9, '0').slice(0, 9)
  return BigInt(ms) * 1_000_000n + BigInt(fraction)
}

function validRange({ window, from, to }: Filters) {
  if (window !== undefined) return !from && !to && isTelemetryWindow(window)
  const start = timestampNs(from)
  const end = timestampNs(to)
  return start !== undefined && end !== undefined && start < end &&
    end - start <= BigInt(windowDurationMs('30d')) * 1_000_000n
}

function filtersFrom(initialFilter?: LogsHashFilter, namespace?: string): Filters {
  const absolute = initialFilter?.from !== undefined || initialFilter?.to !== undefined
  return {
    // Mixed presets and explicit bounds are ambiguous.
    window: absolute && initialFilter?.window !== undefined ? '' : initialFilter?.window ?? (absolute ? undefined : '24h'),
    from: initialFilter?.from ?? '',
    to: initialFilter?.to ?? '',
    namespace: initialFilter?.namespace ?? namespace ?? '',
    releaseGroup: initialFilter?.releaseGroup ?? '',
    routeKey: initialFilter?.routeKey ?? '',
    poolId: initialFilter?.poolId ?? '',
    subject: initialFilter?.subject ?? '',
    operationId: initialFilter?.operationId ?? '',
    statusClass: initialFilter?.statusClass ?? '',
    requestId: initialFilter?.requestId ?? '',
  }
}

export function LogsPage({ client, namespace, onNamespaceChange, onApplyFilters, initialFilter }: LogsPageProps) {
  const { locale } = useI18n()
  const copy = observeCopy[locale]
  const [status, setStatus] = useState<Record<typeof locale, ReturnType<typeof telemetryState>>>()
  const { issue: disabledMessage, note, complete } = status?.[locale] ?? {}
  const [items, setItems] = useState<TelemetryRequestLog[]>([])
  const pinned = useRef<{ source: string; bounds: { from: string; to: string } } | undefined>(undefined)
  const [nextCursor, setNextCursor] = useState<number | undefined>()
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [selected, setSelected] = useState<TelemetryRequestLog | null>(null)
  const [filters, setFilters] = useState<Filters>(() => filtersFrom(initialFilter, namespace))
  const requestSeq = useRef(0)
  const [applied, setApplied] = useState(filters)
  const dirty = JSON.stringify(filters) !== JSON.stringify(applied)
  const invalid = !validRange(filters)

  const load = useCallback(async (active: Filters, pageCursor?: number) => {
    const id = ++requestSeq.current
    setSelected(null)
    setStatus(undefined)
    setItems([])
    setNextCursor(undefined)
    const previous = pageCursor === undefined ? undefined : pinned.current
    pinned.current = undefined
    setLoading(true)
    setError(null)
    try {
      if (!validRange(active)) return
      const access = await client.getCapabilities()
      if (id !== requestSeq.current) return
      const fields = ['operationId', 'routeKey', 'poolId', 'subject', 'statusClass', 'requestId'] as const
      const required = fields.filter((name) => active[name].trim())
      const state = telemetryState(access, 'telemetry.logs', active, required)
      const messages = { en: state, 'zh-CN': telemetryState(access, 'telemetry.logs', active, required, 'zh-CN') }
      if (state.issue) {
        setStatus(messages)
        return
      }
      const supported = access.features['telemetry.logs'].filters
      const continuation = previous && previous.source === state.source && supported.includes('cursor')
      const bounds = previous ? previous.bounds
        : active.window && isTelemetryWindow(active.window) ? windowBounds(active.window) : active
      const page = await client.listTelemetryLogs({
        from: bounds.from,
        to: bounds.to,
        releaseGroup: active.releaseGroup.trim() || undefined,
        namespace: active.namespace.trim() || undefined,
        routeKey: active.routeKey.trim() || undefined,
        poolId: active.poolId.trim() || undefined,
        subject: active.subject.trim() || undefined,
        operationId: active.operationId.trim() || undefined,
        statusClass: active.statusClass || undefined,
        requestId: active.requestId.trim() || undefined,
        limit: supported.includes('limit') ? 50 : undefined,
        cursor: continuation ? pageCursor : undefined,
      })
      if (id !== requestSeq.current) return
      if (!current(access)) { setError(expired); return }
      setItems(page.items)
      setStatus(messages)
      if (state.source && supported.includes('cursor') && page.nextCursor != null && Number.isSafeInteger(page.nextCursor)) {
        pinned.current = { source: state.source, bounds }
        setNextCursor(page.nextCursor)
      }
    } catch (err) {
      if (id !== requestSeq.current) return
      setError(queryFailure(err))
    } finally {
      if (id === requestSeq.current) setLoading(false)
    }
  }, [client])

  // Deep-link backfill: initialFilter is read before the first request and on navigation.
  const deepLinkKey = JSON.stringify(filtersFrom(initialFilter, namespace))
  const lastDeepLink = useRef(deepLinkKey)
  useLayoutEffect(() => {
    if (lastDeepLink.current === deepLinkKey) return
    lastDeepLink.current = deepLinkKey
    const next = filtersFrom(initialFilter, namespace)
    setFilters(next)
    setApplied(next)
  }, [deepLinkKey, initialFilter, namespace])

  useLayoutEffect(() => {
    // Skip superseded mounts before starting capability or log requests.
    const sequence = requestSeq
    const id = sequence.current
    queueMicrotask(() => {
      if (sequence.current === id) void load(applied)
    })
    return () => { sequence.current++ }
  }, [load, applied])

  function update(field: keyof Filters, value: string) {
    setFilters(current => ({ ...current, [field]: value }))
  }

  function apply(next: Filters) {
    if (!validRange(next)) return
    const filter: LogsHashFilter = Object.fromEntries(Object.entries(next)
      .filter(([key, value]) => value?.trim() && !(key === 'window' && value === '24h'))
      .map(([key, value]) => [key, value.trim()]))
    const normalized = filtersFrom(filter)
    setFilters(normalized)
    setApplied(normalized)
    lastDeepLink.current = JSON.stringify(normalized)
    onApplyFilters?.(filter)
    onNamespaceChange?.(normalized.namespace)
  }

  if (disabledMessage && disabledMessage !== denied && disabledMessage !== unsupportedFilter) {
    return (
      <section className="panel panel-body" role="status" data-testid="logs-disabled">
        <p className="eyebrow text-accent">{copy.observationStatus}</p>
        <p className="mt-1 text-sm text-slate-700 [[data-theme=dark]_&]:text-slate-300">{issueText(disabledMessage, locale)}</p>
        <button className="btn" onClick={() => void load(applied)}>{copy.recheckStatus}</button>
      </section>
    )
  }

  return (
    <>
      <div className="stack gap-4" data-testid="request-logs">
        <div className="panel panel-body" data-testid="logs-controls">
          <div className="flex flex-wrap items-end gap-3">
            <label className="stack min-w-[7rem] max-w-full gap-1 text-sm">
              <span className="font-medium text-slate-700 [[data-theme=dark]_&]:text-slate-300">{copy.timeRange}</span>
              <select className="input max-w-full" data-testid="logs-window" value={invalid ? 'invalid' : filters.window ?? 'absolute'}
                onChange={(event) => setFilters({ ...filters, window: event.target.value, from: '', to: '' })}>
                {invalid && <option disabled value="invalid">—</option>}
                {!invalid && !filters.window && <option value="absolute">{filters.from} – {filters.to}</option>}
                {TELEMETRY_WINDOWS.map((option) => (
                  <option key={option} value={option}>{WINDOW_LABELS[option]}</option>
                ))}
              </select>
            </label>
            <FilterField label={copy.releaseGroup} value={filters.releaseGroup} onChange={(value) => update('releaseGroup', value)} testId="logs-filter-group" />
            <FilterField label={copy.namespace} value={filters.namespace} onChange={(value) => update('namespace', value)} testId="logs-filter-namespace" />
            <FilterField label={copy.modelRoutekey} value={filters.routeKey} onChange={(value) => update('routeKey', value)} testId="logs-filter-route" />
            <FilterField label={copy.pool} value={filters.poolId} onChange={(value) => update('poolId', value)} testId="logs-filter-pool" />
            <FilterField label={copy.callerSubject} value={filters.subject} onChange={(value) => update('subject', value)} testId="logs-filter-subject" />
            <label className="stack min-w-[8rem] gap-1 text-sm">
              <span className="font-medium text-slate-700 [[data-theme=dark]_&]:text-slate-300">{copy.operation}</span>
              <select className="input" data-testid="logs-filter-operation" value={filters.operationId} onChange={(event) => update('operationId', event.target.value)}>
                <option value="">{copy.all}</option>
                {filters.operationId && !OPERATIONS.includes(filters.operationId) && <option value={filters.operationId}>{filters.operationId}</option>}
                {OPERATIONS.map((operation) => <option key={operation} value={operation}>{operation}</option>)}
              </select>
            </label>
            <label className="stack min-w-[7rem] gap-1 text-sm">
              <span className="font-medium text-slate-700 [[data-theme=dark]_&]:text-slate-300">{copy.status}</span>
              <select className="input" data-testid="logs-filter-status" value={filters.statusClass} onChange={(event) => update('statusClass', event.target.value)}>
                <option value="">{copy.all}</option>
                {filters.statusClass && !STATUS_CLASSES.includes(filters.statusClass) && <option value={filters.statusClass}>{filters.statusClass}</option>}
                {STATUS_CLASSES.map((statusClass) => <option key={statusClass} value={statusClass}>{statusClass}</option>)}
              </select>
            </label>
            <FilterField label={copy.requestId} value={filters.requestId} onChange={(value) => update('requestId', value)} testId="logs-filter-request-id" />
            <button type="button" className="btn btn-secondary" disabled={invalid || (loading && !dirty)} data-testid="logs-apply" onClick={() => apply(filters)}>
              {copy.applyFilters}
            </button>
            <button type="button" className="btn btn-ghost" onClick={() => apply(filtersFrom(undefined, undefined))}>
              {copy.clear}
            </button>
            <button type="button" className="btn btn-secondary ml-auto" disabled={loading || !validRange(applied)} onClick={() => void load(applied)}>
              <RefreshCw size={16} aria-hidden="true" /> {copy.refresh}
            </button>
          </div>
          <p className="muted mt-2 text-xs">{copy.filtersAreAppliedWithApplyFilters}</p>
        </div>
        {invalid && <p role="alert" data-testid="logs-invalid-range">{copy.invalidLogRange}</p>}
        {dirty && <p role="status">{copy.pending}</p>}
        {note && <p className="muted text-sm">{note}</p>}
        {disabledMessage && <p role="status">{issueText(disabledMessage, locale)}</p>}
        {error ? <p className="banner banner-error" role="alert">{issueText(error, locale)}</p> : null}
        {loading && items.length === 0 ? (
          <p className="muted flex items-center gap-2 text-sm"><LoaderCircle size={16} className="animate-spin" aria-hidden="true" /> {copy.loading}</p>
        ) : null}
        <div className="overflow-x-auto">
          <table className="w-full min-w-[1080px] text-left text-sm">
            <thead>
              <tr className="border-b border-slate-200 text-xs font-semibold tracking-wide text-slate-500 uppercase">
                <th className="py-2 pr-3">{copy.time}</th>
                <th className="py-2 pr-3">{copy.model}</th>
                <th className="py-2 pr-3">{copy.operation}</th>
                <th className="py-2 pr-3">{copy.callerSubject}</th>
                <th className="py-2 pr-3">{copy.poolEndpoint}</th>
                <th className="py-2 pr-3">{copy.status}</th>
                <th className="py-2 pr-3">TTFT</th>
                <th className="py-2 pr-3">{copy.duration}</th>
                <th className="py-2 pr-3">{copy.tokensInOut}</th>
                <th className="py-2">{copy.attempts}</th>
              </tr>
            </thead>
            <tbody>
              {items.map((row) => (
                <tr
                  key={row.id}
                  className="cursor-pointer border-b border-slate-100 hover:bg-slate-50 [[data-theme=dark]_&]:hover:bg-slate-800"
                  data-testid={`log-row-${row.id}`}
                  onClick={() => setSelected(row)}
                >
                  <td className="py-2 pr-3 tabular-nums"><button type="button" className="text-accent underline" aria-label={`${copy.requestDetail} ${row.requestId}`}>{formatTimestamp(row.tsUnixMs)}</button></td>
                  <td className="py-2 pr-3 font-mono text-xs">{row.routeKey || '—'}</td>
                  <td className="py-2 pr-3 font-mono text-xs">{row.operationId || '—'}</td>
                  <td className="py-2 pr-3 text-xs">{row.subject || '—'}</td>
                  <td className="py-2 pr-3 font-mono text-xs">
                    {row.poolId || '—'}
                    <span className="muted block text-xs">{row.endpointId || '—'}</span>
                  </td>
                  <td className="py-2 pr-3 tabular-nums">
                    {row.statusCode || '—'}
                    {row.failureKind && <span className="block text-xs text-red-700">{row.failureKind}</span>}
                  </td>
                  <td className="py-2 pr-3 tabular-nums">{row.ttftMs != null ? formatDuration(row.ttftMs) : '—'}</td>
                  <td className="py-2 pr-3 tabular-nums">{row.durationMs != null ? formatDuration(row.durationMs) : '—'}</td>
                  <TokenCell row={row} />
                  <td className="py-2 tabular-nums">
                    {row.attempts ?? 1}
                    {(row.attempts ?? 1) > 1 ? (
                      <span className="badge badge-pending ml-1" data-testid={`log-failover-${row.id}`}>{copy.failoverX}{row.attempts}</span>
                    ) : null}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        {items.length === 0 && validRange(applied) && !loading && !error && !disabledMessage ? <p className="muted text-sm">{complete ? copy.noRecordsInThisWindowWiden : copy.noRecordsReturnedWindowCoverageIs}</p> : null}
        {nextCursor != null ? (
          <button type="button" className="btn btn-secondary" disabled={loading} data-testid="logs-next-page" onClick={() => void load(applied, nextCursor)}>
            {copy.nextPage}
          </button>
        ) : null}
      </div>
      <RequestLogDrawer
        row={selected}
        onClose={() => setSelected(null)}
        onOpenLogsWithFilter={(field, value) => {
          const next = { ...applied }
          if (field === 'routeKey') next.routeKey = value
          if (field === 'poolId') next.poolId = value
          if (field === 'subject') next.subject = value
          setSelected(null)
          apply(next)
        }}
      />
    </>
  )
}

function TokenCell({ row }: { row: TelemetryRequestLog }) {
  const copy = observeCopy[useI18n().locale]
  const title = usageTitleFor(copy, row.usageAvailability)
  return (
    <td
      className="py-2 pr-3 tabular-nums"
      data-testid={`log-tokens-${row.id}`}
      title={title}
      {...(isUsageUnavailable(row.usageAvailability) ? { 'data-usage': 'unavailable' } : {})}
    >
      {copy.input} <TokenValue value={row.inputTokens} title={title} /> {copy.output} <TokenValue value={row.outputTokens} title={title} />
    </td>
  )
}

function TokenValue({ value, title }: { value?: number | null; title: string }) {
  if (value == null) {
    return <span className="text-slate-400" title={title}>-</span>
  }
  return <>{formatTokenField(value)}</>
}

function FilterField({
  label, value, onChange, testId,
}: {
  label: string
  value: string
  onChange: (value: string) => void
  testId: string
}) {
  return (
    <label className="stack min-w-[8rem] gap-1 text-sm">
      <span className="font-medium text-slate-700 [[data-theme=dark]_&]:text-slate-300">{label}</span>
      <input className="input" data-testid={testId} value={value} onChange={(event) => onChange(event.target.value)} />
    </label>
  )
}
