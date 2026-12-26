import { useI18n } from '../i18n'
import { observeCopy, usageTitleFor } from '../i18n/observe'
import { useState } from 'react'
import { formatCanonicalHashRoute } from '../lib/hashRoute'
import { Copy } from 'lucide-react'
import type { TelemetryRequestLog } from '../api/types'
import { Drawer } from './Drawer'
import {
  attemptFailureKinds,
  formatDuration,
  formatTimestamp,
  formatTokenField,
  parseAttemptFailures,
  usageAvailabilityLabel,
} from '../lib/telemetry'

export function RequestLogDrawer({
  row,
  onClose,
  onOpenLogsWithFilter,
}: {
  row: TelemetryRequestLog | null
  onClose: () => void
  onOpenLogsWithFilter?: (field: 'routeKey' | 'poolId' | 'subject', value: string) => void
}) {
  const copy = observeCopy[useI18n().locale]
  const [copiedId, setCopiedId] = useState<string | null>(null)
  const copied = Boolean(row && copiedId === row.requestId)

  const attempts = row?.attempts ?? 1
  const showFailures = Boolean(row && ((row.result && row.result !== 'completed') || attempts > 1))
  const failures = row ? parseAttemptFailures(row.attemptFailures) : []
  const failureKinds = row?.attemptsSummary?.failureKinds ?? attemptFailureKinds(failures)
  const usageTitle = usageTitleFor(copy, row?.usageAvailability)

  async function copyRequestId(value: string) {
    try {
      await navigator.clipboard?.writeText(value)
      setCopiedId(value)
    } catch {
      setCopiedId(null)
    }
  }

  return (
    <Drawer
      open={Boolean(row)}
      title={copy.requestDetail}
      subtitle={row?.requestId}
      onClose={onClose}
      testId="request-log-drawer"
    >
      {row ? (
        <div className="stack gap-4 text-sm">
          <dl className="stack gap-3" data-testid="request-meta">
            <div>
              <dt className="text-xs font-semibold tracking-wide text-slate-500 uppercase">{copy.requestId}</dt>
              <dd className="mt-0.5 flex items-center gap-2">
                <code className="break-all text-xs">{row.requestId || '—'}</code>
                <button
                  type="button"
                  className="btn btn-secondary text-xs"
                  data-testid="copy-request-id"
                  onClick={() => void copyRequestId(row.requestId)}
                >
                  <Copy size={14} aria-hidden="true" /> {copied ? copy.copied : copy.copy}
                </button>
                {row.requestId && row.namespace && row.releaseGroup &&
                  <a onClick={onClose} href={formatCanonicalHashRoute({ view: 'logs', logsFilter: {
                    requestId: row.requestId, namespace: row.namespace, releaseGroup: row.releaseGroup,
                  } })}>{copy.executionEvidence}</a>}
              </dd>
            </div>
            <Row label={copy.time} value={formatTimestamp(row.tsUnixMs)} />
            <Row label={copy.status} value={row.statusCode ? String(row.statusCode) : '—'} />
            <Row label={copy.result} value={row.result} />
            <Row label={copy.releaseGroup} value={row.releaseGroup} />
            <Row label={copy.entryId} value={row.entryId} />
            <Row label={copy.listener} value={row.listener} />
            <Row label={copy.namespace} value={row.namespace} />
            <Row label={copy.operation} value={row.operationId} />
            <FilterRow label={copy.route} value={row.routeKey} onFilter={onOpenLogsWithFilter} field="routeKey" />
            <FilterRow label={copy.pool} value={row.poolId} onFilter={onOpenLogsWithFilter} field="poolId" />
            <Row label={copy.endpoint} value={row.endpointId} />
            <FilterRow label={copy.subject} value={row.subject} onFilter={onOpenLogsWithFilter} field="subject" />
            <Row label={copy.stream} value={row.stream ? copy.yes : copy.no} />
          </dl>

          <section className="stack gap-2" data-testid="request-lifecycle">
            <p className="text-xs font-semibold tracking-wide text-slate-500 uppercase">{copy.durationTransferLifecycle}</p>
            <LifecycleBar durationMs={row.durationMs} ttftMs={row.ttftMs} stream={row.stream} />
            <div className="flex flex-wrap gap-3 text-xs tabular-nums">
              <span>TTFT <strong>{row.ttftMs != null ? formatDuration(row.ttftMs) : '—'}</strong></span>
              <span>{copy.total} <strong>{row.durationMs != null ? formatDuration(row.durationMs) : '—'}</strong></span>
            </div>
          </section>

          <section className="rounded-lg border border-slate-200 p-3" data-testid="usage-card">
            <div className="flex items-center justify-between gap-2">
              <p className="text-xs font-semibold tracking-wide text-slate-500 uppercase">{copy.authoritativeUsage}</p>
              <span
                className={`badge ${row.usageAvailability === 'reported' ? 'badge-ready' : row.usageAvailability === 'partial' ? 'badge-pending' : 'badge-neutral'}`}
                data-testid="usage-availability"
              >
                {usageAvailabilityLabel(row.usageAvailability)}
              </span>
            </div>
            <dl className="mt-2 grid grid-cols-2 gap-2">
              <UsageField label={copy.availability} value={usageAvailabilityLabel(row.usageAvailability)} />
              <UsageField label={copy.semantics} value={row.usageSemantics} />
              <UsageField label={copy.inputTokens} value={formatTokenField(row.inputTokens)} title={usageTitle} missing={row.inputTokens == null} />
              <UsageField label={copy.outputTokens} value={formatTokenField(row.outputTokens)} title={usageTitle} missing={row.outputTokens == null} />
              <UsageField label={copy.totalTokens} value={formatTokenField(row.totalTokens)} title={usageTitle} missing={row.totalTokens == null} />
            </dl>
            <p className="muted mt-2 text-xs" title={usageTitle}>
              {usageTitle} {copy.estimatesAreForSchedulingAndAdmission}
            </p>
          </section>

          {showFailures ? (
            <section className="stack gap-2" data-testid="failure-diagnostics">
              <p className="text-xs font-semibold tracking-wide text-slate-500 uppercase">{copy.failureRetryDiagnostics}</p>
              <Row label={copy.failureKind} value={row.failureKind} />
              <Row label={copy.attempts} value={String(attempts)} />
              {row.attemptsSummary ? (
                <div className="rounded-lg bg-slate-50 p-2 text-xs" data-testid="attempts-summary">
                  <p>{copy.failedAttempts} {row.attemptsSummary.failureCount ?? row.attemptsSummary.failedAttempts ?? '—'}</p>
                  {failureKinds.length > 0 ? <p className="muted mt-1">{copy.categories} {failureKinds.join(', ')}</p> : null}
                </div>
              ) : null}
              {failures.length > 0 ? (
                <ol className="stack gap-1" data-testid="attempt-failures">
                  {failures.map((failure, index) => (
                    <li key={`${failure.poolId ?? ''}-${failure.failureKind ?? ''}-${index}`} className="rounded-lg border border-slate-200 px-2 py-1 text-xs">
                      <span className="font-mono">{failure.poolId || '—'}</span>
                      <span className="muted"> · </span>
                      <span className="font-medium">{failure.failureKind || 'unclassified'}</span>
                    </li>
                  ))}
                </ol>
              ) : (
                <p className="muted text-xs">{copy.noClassifiedFailedAttemptsRecorded}</p>
              )}
            </section>
          ) : null}

          <p className="muted text-xs">{copy.redactedTerminalFactsOnlyNoPrompts}</p>
        </div>
      ) : null}
    </Drawer>
  )
}

function LifecycleBar({ durationMs, ttftMs, stream }: { durationMs?: number; ttftMs?: number; stream?: boolean }) {
  const copy = observeCopy[useI18n().locale]
  const duration = durationMs ?? 0
  const ttft = ttftMs ?? 0
  const percent = duration > 0 ? Math.min(100, (ttft / duration) * 100) : 0
  return (
    <div className="stack gap-1">
      <div className="flex h-3 w-full overflow-hidden rounded-full bg-slate-100" role="img" aria-label={copy.routingToFirstTokenToCompletion}>
        <div className="bg-indigo-500" style={{ width: `${percent}%` }} title={`${copy.firstToken} ${formatDuration(ttft)}`} />
        <div className="flex-1 bg-emerald-500" title={`${stream ? copy.stream : copy.response} ${copy.completion} ${formatDuration(duration)}`} />
      </div>
      <p className="muted text-xs">{copy.routeDecisionFirstTokenTtft} {stream ? copy.stream : copy.response} {copy.complete}</p>
    </div>
  )
}

function UsageField({ label, value, title, missing }: { label: string; value?: string; title?: string; missing?: boolean }) {
  return (
    <div>
      <dt className="text-xs font-semibold tracking-wide text-slate-500 uppercase">{label}</dt>
      <dd className="mt-0.5 font-mono text-xs tabular-nums">
        {missing ? <span className="text-slate-400" title={title}>-</span> : (value?.trim() ? value : '—')}
      </dd>
    </div>
  )
}

function Row({ label, value }: { label: string; value?: string }) {
  return (
    <div>
      <dt className="text-xs font-semibold tracking-wide text-slate-500 uppercase">{label}</dt>
      <dd className="mt-0.5 break-all font-mono text-xs">{value?.trim() ? value : '—'}</dd>
    </div>
  )
}

function FilterRow({
  label, value, field, onFilter,
}: {
  label: string
  value?: string
  field: 'routeKey' | 'poolId' | 'subject'
  onFilter?: (field: 'routeKey' | 'poolId' | 'subject', value: string) => void
}) {
  const copy = observeCopy[useI18n().locale]
  const trimmed = value?.trim()
  return (
    <div className="flex flex-wrap items-end justify-between gap-2">
      <div className="min-w-0 flex-1">
        <dt className="text-xs font-semibold tracking-wide text-slate-500 uppercase">{label}</dt>
        <dd className="mt-0.5 break-all font-mono text-xs">{trimmed || '—'}</dd>
      </div>
      {trimmed && onFilter ? (
        <button type="button" className="btn btn-secondary text-xs" onClick={() => onFilter(field, trimmed)}>
          {copy.filterLogs}
        </button>
      ) : null}
    </div>
  )
}
