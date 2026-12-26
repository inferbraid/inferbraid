import { useI18n } from '../../i18n'
import { observeCopy } from '../../i18n/observe'
import { formatCount, formatDuration } from '../../lib/telemetry'

/** Dependency-free proportional bar list for Top-N models / subjects / pools. */
export interface HorizontalBarItem {
  id: string
  label: string
  requests?: number
  errors?: number
  totalTokens?: number
  avgLatencyMs?: number
  /** Value used for the bar length; defaults to requests. */
  value?: number
}

export function HorizontalBarList({
  title,
  items,
  onSelect,
  testId,
  emptyLabel,
  actionLabel: customAction,
}: {
  title: string
  items: HorizontalBarItem[]
  onSelect?: (item: HorizontalBarItem) => void
  testId?: string
  emptyLabel?: string
  actionLabel?: string
}) {
  const copy = observeCopy[useI18n().locale]
  const actionLabel = customAction ?? copy.filterLogs
  const max = Math.max(1, ...items.map((item) => item.value ?? item.requests ?? 0))
  return (
    <section className="panel panel-body" data-testid={testId} aria-label={title}>
      <h3>{title}</h3>
      {items.length === 0 ? <p className="muted text-sm">{emptyLabel ?? copy.empty}</p> : (
        <ol className="stack gap-2.5">
          {items.map((item, index) => {
            const value = item.value ?? item.requests ?? 0
            const width = Math.max(2, (Math.max(0, value) / max) * 100)
            return (
              <li key={item.id}>
                <button
                  type="button"
                  className="stack w-full gap-1 rounded-lg p-1 text-left hover:bg-slate-50 [[data-theme=dark]_&]:hover:bg-slate-800"
                  data-testid={testId ? `${testId}-row-${index}` : undefined}
                  aria-label={`${item.label}: ${formatCount(value)} ${copy.requests}${onSelect ? `, ${actionLabel}` : ''}`}
                  onClick={() => onSelect?.(item)}
                  disabled={!onSelect}
                  title={onSelect ? actionLabel : undefined}
                >
                  <span className="flex w-full items-baseline justify-between gap-2 text-sm">
                    <span className="truncate font-medium text-slate-800">{item.label}</span>
                    <span className="tabular-nums text-slate-700 [[data-theme=dark]_&]:text-slate-300">{formatCount(value)}</span>
                  </span>
                  <span className="block h-2 w-full overflow-hidden rounded-full bg-slate-100">
                    <span className="block h-full rounded-full bg-indigo-500" style={{ width: `${width}%` }} />
                  </span>
                  <span className="muted flex flex-wrap gap-x-3 text-xs tabular-nums">
                    {item.errors != null ? <span>{formatCount(item.errors)} {copy.errorCount}</span> : null}
                    {item.totalTokens != null ? <span>{formatCount(item.totalTokens)} tokens</span> : null}
                    {item.avgLatencyMs != null ? <span>{copy.avg} {formatDuration(item.avgLatencyMs)}</span> : null}
                  </span>
                </button>
              </li>
            )
          })}
        </ol>
      )}
    </section>
  )
}
