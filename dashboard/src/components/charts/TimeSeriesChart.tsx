import { useI18n } from '../../i18n'
import { observeCopy } from '../../i18n/observe'
import type { TelemetryTimeseriesPoint } from '../../api/types'
import {
  formatBucketLabel,
  formatCount,
  formatTimestamp,
  timeseriesTsMs,
  type TelemetryWindow,
} from '../../lib/telemetry'

/** Dependency-free SVG chart: request/error columns or stacked input/output token areas. */
export type TimeSeriesMode = 'requests' | 'tokens'

export interface TimeSeriesChartProps {
  points: TelemetryTimeseriesPoint[]
  mode?: TimeSeriesMode
  window?: TelemetryWindow
  height?: number
  ariaLabel?: string
  testId?: string
}

const WIDTH = 640
const PAD_LEFT = 38
const PAD_RIGHT = 8
const PAD_TOP = 10
const PAD_BOTTOM = 26

export function TimeSeriesChart({
  points,
  mode = 'requests',
  window = '24h',
  height = 180,
  ariaLabel,
  testId,
}: TimeSeriesChartProps) {
  const copy = observeCopy[useI18n().locale]
  const plotW = WIDTH - PAD_LEFT - PAD_RIGHT
  const plotH = Math.max(40, height - PAD_TOP - PAD_BOTTOM)
  const label = (point: TelemetryTimeseriesPoint) => {
    const ts = timeseriesTsMs(point)
    return ts ? `${formatTimestamp(ts)} UTC` : copy.unknownTime
  }
  const maxRequests = Math.max(1, ...points.map((p) => Math.max(p.requests ?? 0, p.errors ?? 0)))
  const maxTokens = Math.max(1, ...points.map((p) => Math.max(p.inputTokens ?? 0, p.outputTokens ?? 0)))
  const max = mode === 'tokens' ? maxTokens : maxRequests
  const step = points.length > 0 ? plotW / points.length : plotW
  const barW = Math.max(1, Math.min(18, step * 0.7))
  const x = (index: number) => PAD_LEFT + step * index + (step - barW) / 2
  const lineX = (index: number) => PAD_LEFT + step * index + step / 2
  const y = (value: number) => PAD_TOP + plotH - (Math.max(0, value) / max) * plotH

  const linePath = (field: 'inputTokens' | 'outputTokens') => points
    .map((point, index) => `${index === 0 ? 'M' : 'L'}${lineX(index).toFixed(1)},${y(point[field] ?? 0).toFixed(1)}`)
    .join(' ')
  const areaPath = (field: 'inputTokens' | 'outputTokens') => points.length > 0
    ? `${linePath(field)} L${lineX(points.length - 1).toFixed(1)},${(PAD_TOP + plotH).toFixed(1)} L${lineX(0).toFixed(1)},${(PAD_TOP + plotH).toFixed(1)} Z`
    : ''

  return (
    <div className="stack gap-2" data-testid={testId}>
      <svg
        className="w-full"
        viewBox={`0 0 ${WIDTH} ${height}`}
        role="img"
        aria-label={ariaLabel ?? (mode === 'tokens' ? copy.tokenInputAndOutputOverTime : copy.requestsAndErrorsOverTime)}
        preserveAspectRatio="none"
        style={{ height }}
      >
        {[0, 0.5, 1].map((fraction) => {
          const gridY = PAD_TOP + plotH * (1 - fraction)
          return (
            <g key={fraction}>
              <line x1={PAD_LEFT} x2={WIDTH - PAD_RIGHT} y1={gridY} y2={gridY} stroke="#e2e8f0" strokeWidth="1" />
              <text x={2} y={gridY + 4} fontSize="10" fill="#64748b">{formatCount(Math.round(max * fraction))}</text>
            </g>
          )
        })}
        {mode === 'tokens' ? (
          <g>
            <path d={areaPath('outputTokens')} fill="#10b981" fillOpacity="0.18" />
            <path d={linePath('outputTokens')} fill="none" stroke="#059669" strokeWidth="2" />
            <path d={areaPath('inputTokens')} fill="#4f46e5" fillOpacity="0.18" />
            <path d={linePath('inputTokens')} fill="none" stroke="#4338ca" strokeWidth="2" />
            {points.map((point, index) => (
              <rect
                key={index}
                x={PAD_LEFT + step * index}
                y={PAD_TOP}
                width={step}
                height={plotH}
                fill="transparent"
              >
                <title>{`${label(point)} — ${copy.input} ${formatCount(point.inputTokens ?? 0)} ${copy.output} ${formatCount(point.outputTokens ?? 0)} tokens`}</title>
              </rect>
            ))}
          </g>
        ) : (
          <g>
            {points.map((point, index) => (
              <g key={index}>
                <rect x={x(index)} y={y(point.requests ?? 0)} width={barW} height={Math.max(0, PAD_TOP + plotH - y(point.requests ?? 0))} fill="#6366f1" rx="1">
                  <title>{`${label(point)} — ${formatCount(point.requests ?? 0)} ${copy.requests}, ${formatCount(point.errors ?? 0)} ${copy.errorCount}`}</title>
                </rect>
                {point.errors ? (
                  <rect x={x(index)} y={y(point.errors)} width={barW} height={Math.max(0, PAD_TOP + plotH - y(point.errors))} fill="#f43f5e" fillOpacity="0.85" rx="1">
                    <title>{`${label(point)} — ${formatCount(point.errors)} ${copy.errorCount}`}</title>
                  </rect>
                ) : null}
              </g>
            ))}
          </g>
        )}
        {points.length > 0 ? (
          <g fontSize="10" fill="#64748b">
            <text x={PAD_LEFT} y={height - 6}>{formatBucketLabel(timeseriesTsMs(points[0]), window)}</text>
            <text x={WIDTH / 2} y={height - 6} textAnchor="middle">{formatBucketLabel(timeseriesTsMs(points[Math.floor(points.length / 2)]), window)}</text>
            <text x={WIDTH - PAD_RIGHT} y={height - 6} textAnchor="end">{formatBucketLabel(timeseriesTsMs(points[points.length - 1]), window)}</text>
          </g>
        ) : null}
      </svg>
      <div className="flex flex-wrap gap-3 text-xs text-slate-600">
        {mode === 'tokens' ? (
          <>
            <Legend color="#4338ca" label={copy.inputTokens} />
            <Legend color="#059669" label={copy.outputTokens} />
          </>
        ) : (
          <>
            <Legend color="#6366f1" label={copy.requests} />
            <Legend color="#f43f5e" label={copy.errors} />
          </>
        )}
        <span className="muted">{points.length} {copy.buckets} {window} {copy.window}</span>
      </div>
      {points.length === 0 ? <p className="muted text-xs">{copy.noTimeSeriesBucketsInThis}</p> : null}
    </div>
  )
}

function Legend({ color, label }: { color: string; label: string }) {
  return (
    <span className="inline-flex items-center gap-1.5">
      <span className="inline-block size-2.5 rounded-sm" style={{ backgroundColor: color }} />
      {label}
    </span>
  )
}
