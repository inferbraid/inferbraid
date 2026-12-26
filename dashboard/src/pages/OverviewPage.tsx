import { issueText } from '../i18n/observationIssues'
import { useI18n } from '../i18n'
import { observeCopy } from '../i18n/observe'
import { useCallback, useEffect, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { ChevronRight, LoaderCircle, RefreshCw, WandSparkles } from 'lucide-react'
import type { AdminClient } from '../api/client'
import type {
  ListedResource,
  ResourceKind,
  Status,
  TelemetryOverview,
  TelemetryTopEntry,
} from '../api/types'
import { queryFailure } from '../lib/availability'
import { current, expired, telemetryState } from '../lib/capabilities'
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

export interface OverviewPageProps {
  client: AdminClient
  inventoryKnown?: boolean
  statusKnown?: boolean
  resources: ListedResource[]
  status: Status
  onOpenView: (view: WorkspaceView, filter?: LogsDeepLinkFilter) => void
  onWizard?: () => void
  /** Shared namespace context; App keeps it in sync with Request Logs. */
  initialGroup?: string
  namespace?: string
  /** Applied namespace change, mirrored by App into the hash route. */
  onNamespaceChange?: (value: string) => void
}

export function OverviewPage({
  client,
  resources,
  inventoryKnown = true,
  statusKnown = true,
  status,
  onOpenView,
  onWizard,
  namespace,
  initialGroup = '',
  onNamespaceChange,
}: OverviewPageProps) {
  const { locale } = useI18n()
  const copy = observeCopy[locale]
  const setupSteps: { view: WorkspaceView; title: string; body: string; kind?: ResourceKind }[] = [
    { view: 'credential', kind: 'credential', title: copy.upstreamCredential, body: copy.optionalTheSecretThisGatewaySends },
    { view: 'pool', kind: 'pool', title: copy.backendPool, body: copy.theUpstreamUrlOrSeveralEndpoints },
    { view: 'entry', kind: 'entry', title: copy.entry, body: copy.theHostCallersUseAndTheir },
    { view: 'route', kind: 'route', title: copy.modelRoute, body: copy.thePolicyWhichModelNameGoes },
    { view: 'plugins', title: copy.pluginCenter, body: copy.builtInAndRegisteredPluginsStages },
    { view: 'publish', title: copy.publish, body: copy.previewLocksTheseDraftsVerifyGateway },
  ]
  const groups = getReleaseGroups(status)
  const count = (kind: ResourceKind) => resources.filter((resource) => resource.kind === kind).length
  const [timeWindow, setTimeWindow] = useState<TelemetryWindow>('24h')
  const [namespaceDraft, setNamespaceDraft] = useState(namespace ?? '')
  const [appliedNamespace, setAppliedNamespace] = useState(namespace ?? '')
  const [group, setGroup] = useState(initialGroup)
  const [groupDraft, setGroupDraft] = useState(initialGroup)
  const [coverage, setCoverage] = useState('')
  const [canOpenLogs, setCanOpenLogs] = useState(false)
  const [autoRefresh, setAutoRefresh] = useState(false)
  const [overview, setOverview] = useState<TelemetryOverview | null>(null)
  const [telemetryNote, setTelemetryNote] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [loading, setLoading] = useState(true)
  const requestSeq = useRef(0)

  useLayoutEffect(() => {
    const next = namespace ?? ''
    setNamespaceDraft(next)
    setAppliedNamespace(next)
  }, [namespace])

  const load = useCallback(async () => {
    const id = ++requestSeq.current
    setLoading(true)
    setOverview(null)
    setCoverage('')
    setCanOpenLogs(false)
    setTelemetryNote(null)
    setError(null)
    try {
      const access = await client.getCapabilities()
      if (id !== requestSeq.current) return
      const scope = { namespace: appliedNamespace, releaseGroup: group }
      const { issue, note, complete } = telemetryState(access, 'telemetry.overview', scope, [], locale)
      if (issue) {
        setTelemetryNote(issue)
        return
      }
      setTelemetryNote(null)
      const bounds = windowBounds(timeWindow)
      const data = await client.getTelemetryOverview({
        from: bounds.from,
        to: bounds.to,
        releaseGroup: group || undefined,
        namespace: appliedNamespace.trim() || undefined,
      })
      if (id !== requestSeq.current) return
      if (!current(access)) { setError(expired); return }
      setCanOpenLogs(!telemetryState(access, 'telemetry.logs', scope).issue)
      setCoverage(note ?? '')
      if (!data?.summary || !Number.isFinite(data.summary.totalRequests)) throw new Error('Invalid traffic summary')
      if (!complete && data.summary.totalRequests === 0) {
        setTelemetryNote(copy.noRecordsReturnedRequestVolumeIs)
        return
      }
      if (data.summary.totalRequests === 0) setCoverage([note, copy.noTraffic].filter(Boolean).join(' '))
      setOverview(data)
    } catch (err) {
      if (id !== requestSeq.current) return
      setError(queryFailure(err))
    } finally {
      if (id === requestSeq.current) setLoading(false)
    }
  }, [client, timeWindow, appliedNamespace, group, copy, locale])

  useLayoutEffect(() => {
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
    setGroup(groupDraft.trim())
    onNamespaceChange?.(next)
  }

  function openLogs(field: LogsFilterField, value: string) {
    if (!canOpenLogs) return
    onOpenView('logs', { ...(group ? { releaseGroup: group } : {}), ...logsDeepLinkFilter(field, value), ...(appliedNamespace ? { namespace: appliedNamespace } : {}) })
  }

  const convergence = statusKnown ? (
    <ConvergenceCard
      groups={groups.map((group) => ({ name: group.releaseGroup, converged: group.converged, desiredRevision: group.desiredRevision }))}
      resourceCount={inventoryKnown ? resources.length : undefined}
    />
  ) : null

  const guidance = (
    <>
      <section className="panel panel-body" data-testid="policy-guide">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="min-w-0 max-w-2xl">
            <p className="eyebrow text-accent">{copy.recommendedOrder}</p>
            <h2 className="mt-1">{copy.credentialPoolEntryRouteThenPublish}</h2>
            <p className="muted mt-1">
              {copy.savingDraftsLeavesLiveTrafficUnchanged}
            </p>
          </div>
          <button type="button" className="btn btn-primary" disabled={!onWizard} data-testid="open-policy-wizard" onClick={onWizard}>
            <WandSparkles size={16} aria-hidden="true" /> {copy.addRoutingPolicy}
          </button>
        </div>
      </section>

      <ol className="grid gap-3 md:grid-cols-2 xl:grid-cols-3">
        {setupSteps.map((step, index) => (
          <li key={step.view}>
            <button type="button" className="panel h-full w-full p-4 text-left hover:border-indigo-200" onClick={() => onOpenView(step.view)}>
              <span className="text-xs font-semibold tracking-wide text-slate-500 uppercase">{index + 1}</span>
              <span className="mt-1 flex items-center justify-between gap-2">
                <span className="font-semibold text-slate-950 [[data-theme=dark]_&]:text-slate-100">{step.title}</span>
                <ChevronRight size={16} className="text-slate-400" aria-hidden="true" />
              </span>
              <span className="muted mt-1 block text-sm">{step.body}</span>
              {step.kind && inventoryKnown ? (
                <span className="mt-3 inline-flex rounded-md bg-slate-100 px-2 py-0.5 text-xs font-medium text-slate-600 tabular-nums">
                  {count(step.kind)} {copy.saved}
                </span>
              ) : null}
            </button>
          </li>
        ))}
      </ol>

      <section className="panel panel-body" data-testid="lifecycle-strip" aria-label={copy.configurationLifecycle}>
        <h2>{copy.whatSavedAndLiveMean}</h2>
        <ol className="mt-3 grid gap-3 md:grid-cols-3">
          <li className="rounded-lg border border-slate-200 p-3">
            <p className="text-xs font-semibold tracking-wide text-slate-500 uppercase">{copy.savedConfiguration}</p>
            <p className="mt-1 font-medium">{inventoryKnown ? resources.length : '—'} {copy.declaration}{locale === 'zh-CN' || resources.length === 1 ? '' : 's'}</p>
            <p className="muted mt-1 text-xs">{copy.storedByAdminCallersStillHit}</p>
          </li>
          <li className="rounded-lg border border-slate-200 p-3">
            <p className="text-xs font-semibold tracking-wide text-slate-500 uppercase">{copy.candidate}</p>
            <p className="mt-1 font-medium">{copy.previewThenPublish}</p>
            <p className="muted mt-1 text-xs">{copy.previewLocksOneSetOfDrafts}</p>
          </li>
          <li className="rounded-lg border border-slate-200 p-3">
            <p className="text-xs font-semibold tracking-wide text-slate-500 uppercase">{copy.livePlan}</p>
            {!statusKnown ? <p>{copy.releaseStatusUnknown}</p> : groups.length === 0 ? <p className="muted mt-1 text-sm">{copy.noReleaseGroupReportedYet}</p> : groups.map((group) => (
              <p className="mt-1 text-sm" key={group.releaseGroup}>
                <span className="font-medium">{group.releaseGroup}</span>{' '}
                <span className={`badge ${group.converged ? 'badge-ready' : 'badge-pending'}`}>{group.converged == null ? copy.unknown : group.converged ? copy.converged : copy.notConverged}</span>
                <span className="muted mt-1 block text-xs">
                  {copy.desired} {group.desiredRevision ? <code>{group.desiredRevision}</code> : copy.none}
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
            <span className="text-xs font-semibold tracking-wide text-slate-500 uppercase">{copy.timeWindow}</span>
            <div className="flex flex-wrap gap-1" role="group" aria-label={copy.timeWindow}>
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
            {copy.releaseGroup}
            <input className="input" data-testid="overview-group" value={groupDraft} placeholder={copy.allGroups}
              onChange={(event) => setGroupDraft(event.target.value)} />
          </label>
          <label className="stack min-w-[10rem] gap-1 text-sm">
            <span className="font-medium text-slate-700 [[data-theme=dark]_&]:text-slate-300">{copy.namespace}</span>
            <span className="flex gap-2">
              <input
                className="input"
                data-testid="overview-namespace"
                value={namespaceDraft}
                placeholder={copy.allNamespaces}
                onChange={(event) => setNamespaceDraft(event.target.value)}
                onKeyDown={(event) => {
                  if (event.key === 'Enter') applyNamespace(namespaceDraft)
                }}
              />
              <button type="button" className="btn btn-secondary shrink-0 text-xs" data-testid="overview-apply-namespace" onClick={() => applyNamespace(namespaceDraft)}>
                {copy.apply}
              </button>
            </span>
          </label>
          <label className="flex items-center gap-2 text-sm font-medium text-slate-700 [[data-theme=dark]_&]:text-slate-300">
            <input
              type="checkbox"
              data-testid="overview-auto-refresh"
              checked={autoRefresh}
              onChange={(event) => setAutoRefresh(event.target.checked)}
            />
            {copy.autoRefresh30s}
          </label>
          <button type="button" className="btn btn-secondary ml-auto" disabled={loading} data-testid="overview-refresh" onClick={() => void load()}>
            <RefreshCw size={16} aria-hidden="true" /> {copy.refresh}
          </button>
        </div>
        <p className="muted mt-2 text-xs">
          {group && `${copy.releaseGroup}: ${group} · `}
          {appliedNamespace ? `${copy.namespace}: ${appliedNamespace} · ` : copy.allNamespaceScope}
          {autoRefresh ? copy.refreshingEvery30s : copy.manualRefresh}{copy.percentilesAreExactOnlyForWindows}
        </p>
      </div>

      {coverage && <p className="muted text-sm">{coverage}</p>}
      {error ? <p className="banner banner-error" role="alert">{issueText(error, locale)}</p> : null}
      {loading ? (
        <p className="muted flex items-center gap-2 text-sm"><LoaderCircle size={16} className="animate-spin" aria-hidden="true" /> {copy.loadingTrafficSummary}</p>
      ) : null}

      {telemetryNote ? (
        <section className="panel panel-body" role="status" data-testid="telemetry-disabled">
          <p className="eyebrow text-accent">{copy.observationStatus}</p>
          <h2 className="mt-1">{copy.builtInRequestTelemetry}</h2>
          <p className="mt-1 text-sm text-slate-700 [[data-theme=dark]_&]:text-slate-300">{issueText(telemetryNote, locale)}</p>

        </section>
      ) : null}

      {overview ? (
        <>
          <section className="panel panel-body" data-testid="telemetry-kpis" aria-label={copy.trafficSummary}>
            <p className="eyebrow text-accent">{WINDOW_LABELS[timeWindow]} {copy.window}</p>
            <div className="mt-3 grid gap-3 sm:grid-cols-2 lg:grid-cols-4" data-testid="overview-kpis">
              <KpiCard
                testId="kpi-requests"
                title={copy.requestsSuccessRate}
                value={formatCount(overview.summary.totalRequests)}
                hint={`${copy.successRate} ${formatPercent(overview.summary.successRequests, overview.summary.totalRequests)}`}
              >
                <p>4xx {formatCount(overview.summary.error4xx)} · 5xx {formatCount(overview.summary.error5xx)}</p>
              </KpiCard>
              <KpiCard
                testId="kpi-tokens"
                title={copy.totalTokensAuthoritative}
                value={`${formatCount(overview.summary.totalTokens)} tokens`}
                hint={`${copy.input} ${formatCount(overview.summary.inputTokens)} ${copy.output} ${formatCount(overview.summary.outputTokens)}`}
              >
                <p>{copy.reported} {formatCount(overview.summary.reportedUsageCount)} {copy.partialMissing} {formatCount(overview.summary.missingUsageCount)}</p>
                <p className="muted">{copy.onlyUpstreamReportedUsageIsRecorded}</p>
              </KpiCard>
              <LatencyCard window={timeWindow} overview={overview} />
              {statusKnown && <ConvergenceCard
                groups={groups.map((group) => ({ name: group.releaseGroup, converged: group.converged, desiredRevision: group.desiredRevision }))}
                resourceCount={inventoryKnown ? resources.length : undefined}
                compact
              />}
            </div>
            <button type="button" className="btn btn-secondary mt-4" disabled={!canOpenLogs} onClick={() => onOpenView('logs', group ? { releaseGroup: group } : undefined)}>
              {copy.openRequestLogs}
            </button>
          </section>

          <section className="stack gap-4" data-testid="overview-charts" aria-label={copy.telemetryCharts}>
            <div className="panel panel-body">
              <h3>{copy.requestsErrors}</h3>
              <TimeSeriesChart
                points={overview.timeseries ?? []}
                mode="requests"
                window={timeWindow}
                testId="overview-requests-chart"
              />
            </div>
            <div className="panel panel-body">
              <h3>{copy.tokenInputOutput}</h3>
              <TimeSeriesChart
                points={overview.timeseries ?? []}
                mode="tokens"
                window={timeWindow}
                testId="overview-tokens-chart"
              />
            </div>
          </section>

          <section className="grid gap-4 md:grid-cols-3" data-testid="overview-topn" aria-label={copy.topRankings}>
            <HorizontalBarList
              title={copy.topModels}
              testId="top-models"
              items={toBarItems(overview.topModels)}
              onSelect={canOpenLogs ? (item) => openLogs('routeKey', item.label) : undefined}
            />
            <HorizontalBarList
              title={copy.topCallerSubjects}
              testId="top-subjects"
              items={toBarItems(overview.topSubjects)}
              onSelect={canOpenLogs ? (item) => openLogs('subject', item.label) : undefined}
            />
            <HorizontalBarList
              title={copy.topPools}
              testId="top-pools"
              items={toBarItems(overview.topPools)}
              onSelect={canOpenLogs ? (item) => openLogs('poolId', item.label) : undefined}
            />
          </section>
        </>
      ) : null}

      {telemetryNote || error ? convergence : null}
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
      <p className="mt-1 text-xl font-semibold tabular-nums text-slate-950 [[data-theme=dark]_&]:text-slate-100">{value}</p>
      {hint ? <p className="muted text-xs tabular-nums">{hint}</p> : null}
      <div className="muted mt-2 text-xs leading-snug">{children}</div>
    </div>
  )
}

function LatencyCard({ window, overview }: { window: TelemetryWindow; overview: TelemetryOverview }) {
  const copy = observeCopy[useI18n().locale]
  const latency = overview.latency
  const exact = windowAllowsPercentiles(window) && latency?.exact !== false && latency?.p50LatencyMs != null
  return (
    <KpiCard
      testId="kpi-latency"
      title={copy.latencyTtft}
      value={exact ? formatDuration(latency?.p50LatencyMs) : formatDuration(overview.summary.avgLatencyMs)}
      hint={exact
        ? `P50 ${formatDuration(latency?.p50LatencyMs)} / P95 ${formatDuration(latency?.p95LatencyMs)}`
        : `${copy.avgLatency} ${formatDuration(overview.summary.avgLatencyMs)}`}
    >
      {exact ? (
        <>
          <p>TTFT P50 {formatDuration(latency?.p50TtftMs)} / P95 {formatDuration(latency?.p95TtftMs)}</p>
          <p>{copy.samplesize} {formatCount(latency?.sampleSize)} {copy.exactPercentiles}{WINDOW_LABELS[window]})</p>
        </>
      ) : (
        <>
          <p>{copy.avgTtft} {formatDuration(overview.summary.avgTtftMs)}</p>
          <p>{copy.longWindowMeansOnlySampledPercentiles}</p>
        </>
      )}
    </KpiCard>
  )
}

function ConvergenceCard({
  groups,
  resourceCount,
  compact,
}: {
  groups: { name: string; converged?: boolean; desiredRevision?: string }[]
  resourceCount?: number
  compact?: boolean
}) {
  const copy = observeCopy[useI18n().locale]
  const converged = groups.filter((group) => group.converged).length
  return (
    <div className={compact ? 'rounded-lg border border-slate-200 p-3' : 'panel panel-body'} data-testid="overview-convergence">
      <p className="text-xs font-semibold tracking-wide text-slate-500 uppercase">{copy.gatewayConvergence}</p>
      <p className="mt-1 text-xl font-semibold tabular-nums text-slate-950 [[data-theme=dark]_&]:text-slate-100">
        {groups.some((group) => group.converged == null) ? copy.convergenceUnknown : groups.length ? `${converged} / ${groups.length} ${copy.converged.toLowerCase()}` : copy.noReleaseGroupReported}
      </p>
      <div className="mt-1 flex flex-wrap gap-2">
        {groups.map((group) => (
          <span key={group.name} className={`badge ${group.converged ? 'badge-ready' : 'badge-pending'}`}>
            {group.name}: {group.converged == null ? copy.unknown : group.converged ? copy.converged : copy.notConverged}
          </span>
        ))}
        {resourceCount != null && <span className="badge badge-neutral" data-testid="overview-drafts-badge">{resourceCount} {copy.resourceCount}</span>}
      </div>
      <p className="muted mt-2 text-xs">
        {copy.releaseGroupsReportGatewayConvergenceCheck}
      </p>
      {compact || groups.length !== 1 ? null : (
        <p className="muted mt-1 text-xs">
          {copy.desiredRevision} {groups[0].desiredRevision ? <code>{groups[0].desiredRevision}</code> : copy.none}
        </p>
      )}
    </div>
  )
}
