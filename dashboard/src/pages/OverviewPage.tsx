import { useCallback, useEffect, useRef, useState, type ReactNode } from 'react'
import { ChevronRight, LoaderCircle, RefreshCw, WandSparkles } from 'lucide-react'
import type { AdminClient } from '../api/client'
import { AdminAPIError } from '../api/client'
import type {
  ListedResource,
  ResourceKind,
  Status,
  TelemetryOverview,
  TelemetryTopEntry,
} from '../api/types'
import { ErrorCodes } from '../api/types'
import type { WorkspaceView } from '../components/SideNav'
import { HorizontalBarList, type HorizontalBarItem } from '../components/charts/HorizontalBarList'
import { TimeSeriesChart } from '../components/charts/TimeSeriesChart'
import { getReleaseGroups } from '../lib/release'
import {
  TELEMETRY_WINDOWS,
  WINDOW_LABELS,
  formatCount,
  formatDuration,
  formatPercent,
  logsDeepLinkFilter,
  topEntryName,
  windowAllowsPercentiles,
  windowBounds,
  type LogsDeepLinkFilter,
  type LogsFilterField,
  type TelemetryWindow,
} from '../lib/telemetry'

const setupSteps: { view: WorkspaceView; title: string; body: string; kind?: ResourceKind }[] = [
  { view: 'credential', kind: 'credential', title: 'Upstream credential', body: 'Optional. The secret this gateway sends to the model provider.' },
  { view: 'pool', kind: 'pool', title: 'Backend pool', body: 'The upstream URL, or several endpoints for a self-hosted model.' },
  { view: 'entry', kind: 'entry', title: 'Entry', body: 'The host callers use, and their API key if you require one.' },
  { view: 'route', kind: 'route', title: 'Model route', body: 'The policy: which model name goes to which pool.' },
  { view: 'plugins', title: 'Plugin center', body: 'Built-in and registered plugins, stages, and configuration schemas.' },
  { view: 'publish', title: 'Publish', body: 'Preview locks these drafts. Publish is what makes them live.' },
]

const DISABLED_NOTE = 'Built-in request telemetry is off (telemetry_disabled). This is a configured degradation, not a collection failure: Admin retains no redacted request details. Gateway convergence and the setup guide below are still live. Start the gateway with --enable-telemetry to populate Overview KPIs and Request Logs, or export events with an external Observer.'

export interface OverviewPageProps {
  client: AdminClient
  resources: ListedResource[]
  status: Status
  onOpenView: (view: WorkspaceView, filter?: LogsDeepLinkFilter) => void
  onWizard: () => void
  /** Shared namespace context; App keeps it in sync with Request Logs. */
  namespace?: string
  /** Applied namespace change, mirrored by App into the hash route. */
  onNamespaceChange?: (value: string) => void
}

export function OverviewPage({
  client,
  resources,
  status,
  onOpenView,
  onWizard,
  namespace,
  onNamespaceChange,
}: OverviewPageProps) {
  const groups = getReleaseGroups(status)
  const count = (kind: ResourceKind) => resources.filter((resource) => resource.kind === kind).length
  const [timeWindow, setTimeWindow] = useState<TelemetryWindow>('24h')
  const [namespaceDraft, setNamespaceDraft] = useState(namespace ?? '')
  const [appliedNamespace, setAppliedNamespace] = useState(namespace ?? '')
  const [autoRefresh, setAutoRefresh] = useState(false)
  const [telemetryEnabled, setTelemetryEnabled] = useState<boolean | null>(null)
  const [overview, setOverview] = useState<TelemetryOverview | null>(null)
  const [telemetryNote, setTelemetryNote] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [loading, setLoading] = useState(true)
  const requestSeq = useRef(0)

  useEffect(() => {
    const next = namespace ?? ''
    setNamespaceDraft(next)
    setAppliedNamespace(next)
  }, [namespace])

  const load = useCallback(async () => {
    const id = ++requestSeq.current
    setLoading(true)
    setError(null)
    try {
      const telemStatus = await client.getTelemetryStatus()
      if (id !== requestSeq.current) return
      if (!telemStatus.enabled) {
        setTelemetryEnabled(false)
        setOverview(null)
        setTelemetryNote(telemStatus.reason === 'telemetry_disabled'
          ? DISABLED_NOTE
          : (telemStatus.reason ?? 'Built-in telemetry is not available.'))
        return
      }
      setTelemetryEnabled(true)
      setTelemetryNote(null)
      const bounds = windowBounds(timeWindow)
      const data = await client.getTelemetryOverview({
        from: bounds.from,
        to: bounds.to,
        namespace: appliedNamespace.trim() || undefined,
      })
      if (id !== requestSeq.current) return
      setOverview(data)
    } catch (err) {
      if (id !== requestSeq.current) return
      if (err instanceof AdminAPIError && err.code === ErrorCodes.Unavailable) {
        setTelemetryEnabled(false)
        setOverview(null)
        setTelemetryNote(err.message)
      } else {
        setError(err instanceof Error ? err.message : 'Failed to load telemetry overview.')
      }
    } finally {
      if (id === requestSeq.current) setLoading(false)
    }
  }, [client, timeWindow, appliedNamespace])

  useEffect(() => {
    const seq = requestSeq
    void load()
    return () => { seq.current++ }
  }, [load])

  useEffect(() => {
    if (!autoRefresh) return
    const timer = setInterval(() => { void load() }, 30_000)
    return () => clearInterval(timer)
  }, [autoRefresh, load])

  function applyNamespace(value: string) {
    const next = value.trim()
    setNamespaceDraft(next)
    setAppliedNamespace(next)
    onNamespaceChange?.(next)
  }

  function openLogs(field: LogsFilterField, value: string) {
    onOpenView('logs', { ...logsDeepLinkFilter(field, value), ...(appliedNamespace ? { namespace: appliedNamespace } : {}) })
  }

  const convergence = (
    <ConvergenceCard
      groups={groups.map((group) => ({ name: group.releaseGroup, converged: group.converged, desiredRevision: group.desiredRevision }))}
      draftCount={resources.length}
    />
  )

  const guidance = (
    <>
      <section className="panel panel-body" data-testid="policy-guide">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="min-w-0 max-w-2xl">
            <p className="eyebrow text-accent">Recommended order</p>
            <h2 className="mt-1">Credential, pool, entry, route, then publish</h2>
            <p className="muted mt-1">
              Each menu on the left is one kind of draft. Saving never changes live traffic.
              The wizard creates the four drafts in order if you are setting up a route for the first time.
            </p>
          </div>
          <button type="button" className="btn btn-primary" data-testid="open-policy-wizard" onClick={onWizard}>
            <WandSparkles size={16} aria-hidden="true" /> Add routing policy
          </button>
        </div>
      </section>

      <ol className="grid gap-3 md:grid-cols-2 xl:grid-cols-3">
        {setupSteps.map((step, index) => (
          <li key={step.view}>
            <button type="button" className="panel h-full w-full p-4 text-left hover:border-indigo-200" onClick={() => onOpenView(step.view)}>
              <span className="text-xs font-semibold tracking-wide text-slate-500 uppercase">{index + 1}</span>
              <span className="mt-1 flex items-center justify-between gap-2">
                <span className="font-semibold text-slate-950">{step.title}</span>
                <ChevronRight size={16} className="text-slate-400" aria-hidden="true" />
              </span>
              <span className="muted mt-1 block text-sm">{step.body}</span>
              {step.kind ? (
                <span className="mt-3 inline-flex rounded-md bg-slate-100 px-2 py-0.5 text-xs font-medium text-slate-600 tabular-nums">
                  {count(step.kind)} saved
                </span>
              ) : null}
            </button>
          </li>
        ))}
      </ol>

      <section className="panel panel-body" data-testid="lifecycle-strip" aria-label="Configuration lifecycle">
        <h2>What “saved” and “live” mean</h2>
        <ol className="mt-3 grid gap-3 md:grid-cols-3">
          <li className="rounded-lg border border-slate-200 p-3">
            <p className="text-xs font-semibold tracking-wide text-slate-500 uppercase">Drafts</p>
            <p className="mt-1 font-medium">{resources.length} declaration{resources.length === 1 ? '' : 's'}</p>
            <p className="muted mt-1 text-xs">Stored by Admin. Callers still hit the previous live plan. Only an Observer mounted on an Entry emits access logs asynchronously; with no Observer there is no access log.</p>
          </li>
          <li className="rounded-lg border border-slate-200 p-3">
            <p className="text-xs font-semibold tracking-wide text-slate-500 uppercase">Candidate</p>
            <p className="mt-1 font-medium">Preview, then publish</p>
            <p className="muted mt-1 text-xs">Preview locks one set of drafts. Publish warms that set before it can serve.</p>
          </li>
          <li className="rounded-lg border border-slate-200 p-3">
            <p className="text-xs font-semibold tracking-wide text-slate-500 uppercase">Live plan</p>
            {groups.length === 0 ? <p className="muted mt-1 text-sm">No release group reported yet.</p> : groups.map((group) => (
              <p className="mt-1 text-sm" key={group.releaseGroup}>
                <span className="font-medium">{group.releaseGroup}</span>{' '}
                <span className={`badge ${group.converged ? 'badge-ready' : 'badge-pending'}`}>{group.converged ? 'Converged' : 'Not converged'}</span>
                <span className="muted mt-1 block text-xs">
                  Desired {group.desiredRevision ? <code>{group.desiredRevision}</code> : 'none yet'}
                </span>
              </p>
            ))}
          </li>
        </ol>
      </section>
    </>
  )

  return (
    <div className="stack gap-5" data-testid="overview">
      <div className="panel panel-body" data-testid="overview-controls">
        <div className="flex flex-wrap items-end gap-3">
          <div className="stack gap-1">
            <span className="text-xs font-semibold tracking-wide text-slate-500 uppercase">Time window</span>
            <div className="flex flex-wrap gap-1" role="group" aria-label="Time window">
              {TELEMETRY_WINDOWS.map((option) => (
                <button
                  key={option}
                  type="button"
                  className={`btn text-xs ${timeWindow === option ? 'btn-primary' : 'btn-secondary'}`}
                  data-testid={`overview-window-${option}`}
                  aria-pressed={timeWindow === option}
                  onClick={() => setTimeWindow(option)}
                >
                  {WINDOW_LABELS[option]}
                </button>
              ))}
            </div>
          </div>
          <label className="stack min-w-[10rem] gap-1 text-sm">
            <span className="font-medium text-slate-700">Namespace</span>
            <span className="flex gap-2">
              <input
                className="input"
                data-testid="overview-namespace"
                value={namespaceDraft}
                placeholder="All namespaces"
                onChange={(event) => setNamespaceDraft(event.target.value)}
                onKeyDown={(event) => {
                  if (event.key === 'Enter') applyNamespace(namespaceDraft)
                }}
              />
              <button type="button" className="btn btn-secondary text-xs" data-testid="overview-apply-namespace" onClick={() => applyNamespace(namespaceDraft)}>
                Apply
              </button>
            </span>
          </label>
          <label className="flex items-center gap-2 text-sm font-medium text-slate-700">
            <input
              type="checkbox"
              data-testid="overview-auto-refresh"
              checked={autoRefresh}
              onChange={(event) => setAutoRefresh(event.target.checked)}
            />
            Auto refresh (30s)
          </label>
          <button type="button" className="btn btn-secondary ml-auto" disabled={loading} data-testid="overview-refresh" onClick={() => void load()}>
            <RefreshCw size={16} aria-hidden="true" /> Refresh
          </button>
        </div>
        <p className="muted mt-2 text-xs">
          {appliedNamespace ? `Namespace: ${appliedNamespace} · ` : 'All namespaces · '}
          {autoRefresh ? 'Refreshing every 30s' : 'Manual refresh'}. Percentiles are exact only for windows of 24h or less.
        </p>
      </div>

      {error ? <p className="banner banner-error" role="alert">{error}</p> : null}
      {loading && telemetryEnabled === null ? (
        <p className="muted flex items-center gap-2 text-sm"><LoaderCircle size={16} className="animate-spin" aria-hidden="true" /> Loading traffic summary…</p>
      ) : null}

      {telemetryEnabled === false || telemetryNote ? (
        <section className="panel panel-body" data-testid="telemetry-disabled">
          <p className="eyebrow text-accent">Observe · degraded</p>
          <h2 className="mt-1">Built-in request logs are not enabled</h2>
          <p className="mt-1 text-sm text-slate-700">{telemetryNote}</p>
          <p className="muted mt-2 text-xs">Gateway convergence below remains available; no telemetry collection failure is implied.</p>
        </section>
      ) : null}

      {telemetryEnabled && overview ? (
        <>
          <section className="panel panel-body" data-testid="telemetry-kpis" aria-label="Traffic summary">
            <p className="eyebrow text-accent">{WINDOW_LABELS[timeWindow]} window</p>
            <div className="mt-3 grid gap-3 sm:grid-cols-2 lg:grid-cols-4" data-testid="overview-kpis">
              <KpiCard
                testId="kpi-requests"
                title="Requests & success rate"
                value={formatCount(overview.summary.totalRequests)}
                hint={`Success rate ${formatPercent(overview.summary.successRequests, overview.summary.totalRequests)}`}
              >
                <p>4xx {formatCount(overview.summary.error4xx)} · 5xx {formatCount(overview.summary.error5xx)}</p>
              </KpiCard>
              <KpiCard
                testId="kpi-tokens"
                title="Total tokens (authoritative)"
                value={`${formatCount(overview.summary.totalTokens)} tokens`}
                hint={`in ${formatCount(overview.summary.inputTokens)} / out ${formatCount(overview.summary.outputTokens)}`}
              >
                <p>reported {formatCount(overview.summary.reportedUsageCount)} · partial / missing {formatCount(overview.summary.missingUsageCount)}</p>
                <p className="muted">Only upstream-reported usage is recorded; estimates are for scheduling, never billed.</p>
              </KpiCard>
              <LatencyCard window={timeWindow} overview={overview} />
              <ConvergenceCard
                groups={groups.map((group) => ({ name: group.releaseGroup, converged: group.converged, desiredRevision: group.desiredRevision }))}
                draftCount={resources.length}
                compact
              />
            </div>
            <button type="button" className="btn btn-secondary mt-4" onClick={() => onOpenView('logs')}>
              Open request logs
            </button>
          </section>

          <section className="stack gap-4" data-testid="overview-charts" aria-label="Telemetry charts">
            <div className="panel panel-body">
              <h3>Requests & errors</h3>
              <TimeSeriesChart
                points={overview.timeseries ?? []}
                mode="requests"
                window={timeWindow}
                testId="overview-requests-chart"
              />
            </div>
            <div className="panel panel-body">
              <h3>Token input / output</h3>
              <TimeSeriesChart
                points={overview.timeseries ?? []}
                mode="tokens"
                window={timeWindow}
                testId="overview-tokens-chart"
              />
            </div>
          </section>

          <section className="grid gap-4 md:grid-cols-3" data-testid="overview-topn" aria-label="Top rankings">
            <HorizontalBarList
              title="Top models"
              testId="top-models"
              items={toBarItems(overview.topModels)}
              onSelect={(item) => openLogs('routeKey', item.label)}
            />
            <HorizontalBarList
              title="Top caller subjects"
              testId="top-subjects"
              items={toBarItems(overview.topSubjects)}
              onSelect={(item) => openLogs('subject', item.label)}
            />
            <HorizontalBarList
              title="Top pools"
              testId="top-pools"
              items={toBarItems(overview.topPools)}
              onSelect={(item) => openLogs('poolId', item.label)}
            />
          </section>
        </>
      ) : null}

      {telemetryEnabled === false || telemetryNote ? convergence : null}
      {guidance}
    </div>
  )
}

function toBarItems(entries?: TelemetryTopEntry[]): HorizontalBarItem[] {
  return (entries ?? []).map((entry) => {
    const label = topEntryName(entry)
    return {
      id: label,
      label,
      requests: entry.requests,
      errors: entry.errors,
      totalTokens: entry.totalTokens,
      avgLatencyMs: entry.avgLatencyMs,
    }
  })
}

function KpiCard({
  title, value, hint, testId, children,
}: {
  title: string
  value: string | number
  hint?: string
  testId?: string
  children?: ReactNode
}) {
  return (
    <div className="rounded-lg border border-slate-200 p-3" data-testid={testId}>
      <p className="text-xs font-semibold tracking-wide text-slate-500 uppercase">{title}</p>
      <p className="mt-1 text-xl font-semibold tabular-nums text-slate-950">{value}</p>
      {hint ? <p className="muted text-xs tabular-nums">{hint}</p> : null}
      <div className="muted mt-2 text-xs leading-snug">{children}</div>
    </div>
  )
}

function LatencyCard({ window, overview }: { window: TelemetryWindow; overview: TelemetryOverview }) {
  const latency = overview.latency
  const exact = windowAllowsPercentiles(window) && latency?.exact !== false && latency?.p50LatencyMs != null
  return (
    <KpiCard
      testId="kpi-latency"
      title="Latency & TTFT"
      value={exact ? formatDuration(latency?.p50LatencyMs) : formatDuration(overview.summary.avgLatencyMs)}
      hint={exact
        ? `P50 ${formatDuration(latency?.p50LatencyMs)} / P95 ${formatDuration(latency?.p95LatencyMs)}`
        : `Avg latency ${formatDuration(overview.summary.avgLatencyMs)}`}
    >
      {exact ? (
        <>
          <p>TTFT P50 {formatDuration(latency?.p50TtftMs)} / P95 {formatDuration(latency?.p95TtftMs)}</p>
          <p>sampleSize {formatCount(latency?.sampleSize)} · exact percentiles ({WINDOW_LABELS[window]})</p>
        </>
      ) : (
        <>
          <p>Avg TTFT {formatDuration(overview.summary.avgTtftMs)}</p>
          <p>Long window: means only; sampled percentiles are not reported as exact.</p>
        </>
      )}
    </KpiCard>
  )
}

function ConvergenceCard({
  groups,
  draftCount,
  compact,
}: {
  groups: { name: string; converged: boolean; desiredRevision?: string }[]
  draftCount: number
  compact?: boolean
}) {
  const converged = groups.filter((group) => group.converged).length
  return (
    <div className={compact ? 'rounded-lg border border-slate-200 p-3' : 'panel panel-body'} data-testid="overview-convergence">
      <p className="text-xs font-semibold tracking-wide text-slate-500 uppercase">Gateway Convergence</p>
      <p className="mt-1 text-xl font-semibold tabular-nums text-slate-950">
        {groups.length ? `${converged} / ${groups.length} converged` : 'No release group reported'}
      </p>
      <div className="mt-1 flex flex-wrap gap-2">
        {groups.map((group) => (
          <span key={group.name} className={`badge ${group.converged ? 'badge-ready' : 'badge-pending'}`}>
            {group.name}: {group.converged ? 'Converged' : 'Not converged'}
          </span>
        ))}
        <span className="badge badge-neutral" data-testid="overview-drafts-badge">{draftCount} drafts · unpublished</span>
      </div>
      <p className="muted mt-2 text-xs">
        Online DP: — (Admin status reports release group convergence, not instance counts; check Releases for members).
      </p>
      {compact ? null : (
        <p className="muted mt-1 text-xs">
          Desired revision: {groups[0]?.desiredRevision ? <code>{groups[0].desiredRevision}</code> : 'none yet'}.
        </p>
      )}
    </div>
  )
}
