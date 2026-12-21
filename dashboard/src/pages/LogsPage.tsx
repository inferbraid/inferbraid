import { useCallback, useEffect, useRef, useState } from 'react'
import { LoaderCircle, RefreshCw } from 'lucide-react'
import type { AdminClient } from '../api/client'
import { AdminAPIError } from '../api/client'
import type { TelemetryRequestLog } from '../api/types'
import { ErrorCodes } from '../api/types'
import { RequestLogDrawer } from '../components/RequestLogDrawer'
import {
  TELEMETRY_WINDOWS,
  WINDOW_LABELS,
  formatDuration,
  formatTimestamp,
  formatTokenField,
  isUsageUnavailable,
  usageAvailabilityTitle,
  windowBounds,
  type TelemetryWindow,
} from '../lib/telemetry'

export interface LogsPageProps {
  client: AdminClient
  /** Shared namespace context; kept in sync with Overview through App/hash route. */
  namespace?: string
  /** Applied namespace change, mirrored by App into the hash route. */
  onNamespaceChange?: (value: string) => void
  initialFilter?: {
    routeKey?: string
    poolId?: string
    subject?: string
    namespace?: string
    operationId?: string
    statusClass?: string
    requestId?: string
  }
}

interface Filters {
  window: TelemetryWindow
  namespace: string
  routeKey: string
  poolId: string
  subject: string
  operationId: string
  statusClass: string
  requestId: string
}

const OPERATIONS = ['openai.chat', 'openai.responses', 'anthropic.messages'] as const
const STATUS_CLASSES = ['2xx', '4xx', '5xx'] as const

function filtersFrom(initialFilter: LogsPageProps['initialFilter'], namespace?: string): Filters {
  return {
    window: '24h',
    namespace: initialFilter?.namespace ?? namespace ?? '',
    routeKey: initialFilter?.routeKey ?? '',
    poolId: initialFilter?.poolId ?? '',
    subject: initialFilter?.subject ?? '',
    operationId: initialFilter?.operationId ?? '',
    statusClass: initialFilter?.statusClass ?? '',
    requestId: initialFilter?.requestId ?? '',
  }
}

export function LogsPage({ client, namespace, onNamespaceChange, initialFilter }: LogsPageProps) {
  const [disabledMessage, setDisabledMessage] = useState<string | null>(null)
  const [items, setItems] = useState<TelemetryRequestLog[]>([])
  const [cursor, setCursor] = useState<number | undefined>()
  const [nextCursor, setNextCursor] = useState<number | undefined>()
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [selected, setSelected] = useState<TelemetryRequestLog | null>(null)
  const [filters, setFilters] = useState<Filters>(() => filtersFrom(initialFilter, namespace))
  const filtersRef = useRef(filters)
  useEffect(() => { filtersRef.current = filters }, [filters])

  const load = useCallback(async (pageCursor?: number, override?: Filters) => {
    const active = override ?? filtersRef.current
    setLoading(true)
    setError(null)
    try {
      const status = await client.getTelemetryStatus()
      if (!status.enabled) {
        setDisabledMessage(status.reason === 'telemetry_disabled'
          ? 'Built-in request telemetry is not enabled (telemetry_disabled). No redacted request details are retained by Admin; this is a configured degradation, not a collection failure. Start the gateway with --enable-telemetry to retain request logs.'
          : (status.reason ?? 'Telemetry is unavailable.'))
        setItems([])
        setNextCursor(undefined)
        return
      }
      setDisabledMessage(null)
      const bounds = windowBounds(active.window)
      const page = await client.listTelemetryLogs({
        from: bounds.from,
        to: bounds.to,
        namespace: active.namespace.trim() || undefined,
        routeKey: active.routeKey.trim() || undefined,
        poolId: active.poolId.trim() || undefined,
        subject: active.subject.trim() || undefined,
        operationId: active.operationId.trim() || undefined,
        statusClass: active.statusClass || undefined,
        requestId: active.requestId.trim() || undefined,
        limit: 50,
        cursor: pageCursor,
      })
      setItems(page.items)
      setCursor(pageCursor)
      setNextCursor(page.nextCursor)
    } catch (err) {
      if (err instanceof AdminAPIError && err.code === ErrorCodes.Unavailable) {
        setDisabledMessage(err.message)
        setItems([])
      } else {
        setError(err instanceof Error ? err.message : 'Failed to load logs.')
      }
    } finally {
      setLoading(false)
    }
  }, [client])

  // Deep-link backfill: initialFilter is read before the first request and on navigation.
  const deepLinkKey = JSON.stringify([
    initialFilter?.routeKey ?? '',
    initialFilter?.poolId ?? '',
    initialFilter?.subject ?? '',
    initialFilter?.namespace ?? '',
    initialFilter?.operationId ?? '',
    initialFilter?.statusClass ?? '',
    initialFilter?.requestId ?? '',
    namespace ?? '',
  ])
  const lastDeepLink = useRef(deepLinkKey)
  useEffect(() => {
    if (lastDeepLink.current === deepLinkKey) return
    lastDeepLink.current = deepLinkKey
    const next = filtersFrom(initialFilter, namespace)
    setFilters(next)
    filtersRef.current = next
    void load(undefined, next)
  }, [deepLinkKey, initialFilter, namespace, load])

  useEffect(() => {
    void load()
  }, [client, load])

  function update(field: keyof Filters, value: string) {
    setFilters((current) => ({ ...current, [field]: value }))
  }

  function apply(next: Filters) {
    setFilters(next)
    filtersRef.current = next
    onNamespaceChange?.(next.namespace.trim())
    void load(undefined, next)
  }

  if (disabledMessage) {
    return (
      <section className="panel panel-body" data-testid="logs-disabled">
        <p className="eyebrow text-accent">Observe · degraded</p>
        <p className="mt-1 text-sm text-slate-700">{disabledMessage}</p>
      </section>
    )
  }

  return (
    <>
      <div className="stack gap-4" data-testid="request-logs">
        <div className="panel panel-body" data-testid="logs-controls">
          <div className="flex flex-wrap items-end gap-3">
            <label className="stack min-w-[7rem] gap-1 text-sm">
              <span className="font-medium text-slate-700">Time range</span>
              <select className="input" data-testid="logs-window" value={filters.window} onChange={(event) => update('window', event.target.value)}>
                {TELEMETRY_WINDOWS.map((option) => (
                  <option key={option} value={option}>{WINDOW_LABELS[option]}</option>
                ))}
              </select>
            </label>
            <FilterField label="Namespace" value={filters.namespace} onChange={(value) => update('namespace', value)} testId="logs-filter-namespace" />
            <FilterField label="Model (routeKey)" value={filters.routeKey} onChange={(value) => update('routeKey', value)} testId="logs-filter-route" />
            <FilterField label="Pool" value={filters.poolId} onChange={(value) => update('poolId', value)} testId="logs-filter-pool" />
            <FilterField label="Caller Subject" value={filters.subject} onChange={(value) => update('subject', value)} testId="logs-filter-subject" />
            <label className="stack min-w-[8rem] gap-1 text-sm">
              <span className="font-medium text-slate-700">Operation</span>
              <select className="input" data-testid="logs-filter-operation" value={filters.operationId} onChange={(event) => update('operationId', event.target.value)}>
                <option value="">All</option>
                {OPERATIONS.map((operation) => <option key={operation} value={operation}>{operation}</option>)}
              </select>
            </label>
            <label className="stack min-w-[7rem] gap-1 text-sm">
              <span className="font-medium text-slate-700">Status</span>
              <select className="input" data-testid="logs-filter-status" value={filters.statusClass} onChange={(event) => update('statusClass', event.target.value)}>
                <option value="">All</option>
                {STATUS_CLASSES.map((statusClass) => <option key={statusClass} value={statusClass}>{statusClass}</option>)}
              </select>
            </label>
            <FilterField label="Request ID" value={filters.requestId} onChange={(value) => update('requestId', value)} testId="logs-filter-request-id" />
            <button type="button" className="btn btn-secondary" disabled={loading} data-testid="logs-apply" onClick={() => apply(filters)}>
              Apply filters
            </button>
            <button type="button" className="btn btn-ghost" disabled={loading} onClick={() => apply(filtersFrom(undefined, undefined))}>
              Clear
            </button>
            <button type="button" className="btn btn-secondary ml-auto" disabled={loading} onClick={() => void load(cursor)}>
              <RefreshCw size={16} aria-hidden="true" /> Refresh
            </button>
          </div>
          <p className="muted mt-2 text-xs">Filters are applied with Apply filters; request ID is an exact lookup. Cursor pagination keeps the applied filter set.</p>
        </div>
        {error ? <p className="banner banner-error" role="alert">{error}</p> : null}
        {loading && items.length === 0 ? (
          <p className="muted flex items-center gap-2 text-sm"><LoaderCircle size={16} className="animate-spin" aria-hidden="true" /> Loading…</p>
        ) : null}
        <div className="overflow-x-auto">
          <table className="w-full min-w-[1080px] text-left text-sm">
            <thead>
              <tr className="border-b border-slate-200 text-xs font-semibold tracking-wide text-slate-500 uppercase">
                <th className="py-2 pr-3">Time</th>
                <th className="py-2 pr-3">Model</th>
                <th className="py-2 pr-3">Operation</th>
                <th className="py-2 pr-3">Caller Subject</th>
                <th className="py-2 pr-3">Pool / Endpoint</th>
                <th className="py-2 pr-3">Status</th>
                <th className="py-2 pr-3">TTFT</th>
                <th className="py-2 pr-3">Duration</th>
                <th className="py-2 pr-3">Tokens in / out</th>
                <th className="py-2">Attempts</th>
              </tr>
            </thead>
            <tbody>
              {items.map((row) => (
                <tr
                  key={row.id}
                  className="cursor-pointer border-b border-slate-100 hover:bg-slate-50"
                  data-testid={`log-row-${row.id}`}
                  onClick={() => setSelected(row)}
                >
                  <td className="py-2 pr-3 tabular-nums">{formatTimestamp(row.tsUnixMs)}</td>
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
                      <span className="badge badge-pending ml-1" data-testid={`log-failover-${row.id}`}>Failover x{row.attempts}</span>
                    ) : null}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        {items.length === 0 && !loading ? <p className="muted text-sm">No requests in this window.</p> : null}
        {nextCursor ? (
          <button type="button" className="btn btn-secondary" disabled={loading} data-testid="logs-next-page" onClick={() => void load(nextCursor)}>
            Next page
          </button>
        ) : null}
      </div>
      <RequestLogDrawer
        row={selected}
        onClose={() => setSelected(null)}
        onOpenLogsWithFilter={(field, value) => {
          const next = { ...filtersRef.current }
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
  const title = usageAvailabilityTitle(row.usageAvailability)
  return (
    <td
      className="py-2 pr-3 tabular-nums"
      data-testid={`log-tokens-${row.id}`}
      title={title}
      {...(isUsageUnavailable(row.usageAvailability) ? { 'data-usage': 'unavailable' } : {})}
    >
      in <TokenValue value={row.inputTokens} title={title} /> / out <TokenValue value={row.outputTokens} title={title} />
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
      <span className="font-medium text-slate-700">{label}</span>
      <input className="input" data-testid={testId} value={value} onChange={(event) => onChange(event.target.value)} />
    </label>
  )
}
