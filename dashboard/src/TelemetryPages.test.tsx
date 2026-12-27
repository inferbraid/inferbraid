import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { AdminAPIError, AdminClient } from './api/client'
import {
  createAdminFixtureFetch,
  createDefaultFixtureState,
  createDemoTelemetryLogs,
  createDemoTelemetryOverview,
  DEMO_TELEMETRY_CALLER_KEY_STATS,
  setFixtureTelemetryEnabled,
  type FixtureState,
} from './api/fixture'
import type { ListedResource, Status } from './api/types'
import { RequestLogDrawer } from './components/RequestLogDrawer'
import { assertNoSecretPersistence } from './lib/secrets'
import {
  bucketMs,
  formatLogsDeepLink,
  logsDeepLinkFilter,
  parseAttemptFailures,
  topEntryName,
  usageAvailabilityTitle,
  windowBounds,
  windowDurationMs,
} from './lib/telemetry'
import { LocaleProvider, LOCALE_STORAGE_KEY } from './i18n'
import { LogsPage } from './pages/LogsPage'
import { OverviewPage } from './pages/OverviewPage'

const status: Status = {
  releaseGroups: [{ releaseGroup: 'default', desiredRevision: 'base-1', converged: true }],
}
const resources: ListedResource[] = []

function makeClient(state: FixtureState = createDefaultFixtureState(), urls: string[] = []): AdminClient {
  const fixtureFetch = createAdminFixtureFetch(state)
  const fetchImpl: typeof fetch = async (input, init) => {
    urls.push(String(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url))
    return fixtureFetch(input, init)
  }
  return new AdminClient({ getToken: () => 'test-token', fetchImpl })
}

function overviewUrls(urls: string[]): string[] {
  return urls.filter((url) => url.includes('/telemetry/overview'))
}

function logUrls(urls: string[]): string[] {
  return urls.filter((url) => url.includes('/telemetry/logs'))
}

function renderOverview(state?: FixtureState, urls: string[] = []) {
  const onOpenView = vi.fn()
  const client = makeClient(state, urls)
  render(
    <OverviewPage
      client={client}
      resources={resources}
      status={status}
      onOpenView={onOpenView}
      onWizard={vi.fn()}
    />,
  )
  return { client, onOpenView }
}

beforeEach(() => {
  localStorage.clear()
  sessionStorage.clear()
})

afterEach(() => {
  vi.useRealTimers()
})

describe('Overview telemetry dashboard', () => {
  it.each([
    ['en', 42, 24, 16, 'reported 24 · missing 16', 'partial and not-applicable'],
    ['zh-CN', 42, 24, 16, '已上报 24 · 缺失 16', '部分上报和不适用'],
    ['en', 1, 0, 0, 'reported 0 · missing 0', 'partial and not-applicable'],
    ['zh-CN', 1, 0, 0, '已上报 0 · 缺失 0', '部分上报和不适用'],
  ] as const)('shows the explicit missing count in %s for %i requests', async (
    locale, totalRequests, reportedUsageCount, missingUsageCount, counts, exclusions,
  ) => {
    const state = createDefaultFixtureState()
    state.telemetryOverview = createDemoTelemetryOverview()
    Object.assign(state.telemetryOverview.summary, { totalRequests, reportedUsageCount, missingUsageCount })
    localStorage.setItem(LOCALE_STORAGE_KEY, locale)
    render(<LocaleProvider>
      <OverviewPage client={makeClient(state)} resources={resources} status={status} onOpenView={vi.fn()} onWizard={vi.fn()} />
    </LocaleProvider>)
    const card = await screen.findByTestId('kpi-tokens')
    expect(card).toHaveTextContent(counts)
    expect(card).toHaveTextContent(exclusions)
  })

  it('renders four KPI cards, SVG charts and Top-N bars when telemetry is enabled', async () => {
    const urls: string[] = []
    renderOverview(undefined, urls)
    expect(await screen.findByTestId('telemetry-kpis')).toBeInTheDocument()
    expect(screen.queryByTestId('telemetry-disabled')).not.toBeInTheDocument()

    const kpis = screen.getByTestId('overview-kpis')
    expect(within(kpis).getByTestId('kpi-requests')).toHaveTextContent(/Requests & success rate/i)
    expect(within(kpis).getByTestId('kpi-tokens')).toHaveTextContent(/Only upstream-reported usage/i)
    expect(within(kpis).getByTestId('kpi-latency')).toHaveTextContent(/sampleSize/)
    expect(within(kpis).getByTestId('overview-convergence')).toHaveTextContent(/1 \/ 1 converged/)

    expect(within(kpis).getByTestId('overview-drafts-badge')).toHaveTextContent('configuration resources')
    expect(kpis).not.toHaveTextContent(/drafts · unpublished/)

    expect(screen.getByTestId('overview-requests-chart').querySelector('svg')).toBeTruthy()
    expect(screen.getByTestId('overview-tokens-chart').querySelector('svg')).toBeTruthy()
    expect(screen.getAllByTestId(/^top-models-row-/)).toHaveLength(3)
    expect(screen.getAllByTestId(/^top-subjects-row-/)).toHaveLength(3)
    expect(screen.getAllByTestId(/^top-pools-row-/)).toHaveLength(2)

    const query = new URL(overviewUrls(urls)[0], 'http://dashboard.local').searchParams
    expect(query.get('from')).toBeTruthy()
    expect(query.get('to')).toBeTruthy()
  })

  it('degrades clearly when status is off and keeps convergence plus guidance', async () => {
    const state = createDefaultFixtureState()
    setFixtureTelemetryEnabled(state, false)
    const urls: string[] = []
    renderOverview(state, urls)
    expect(await screen.findByTestId('telemetry-disabled')).toHaveTextContent(/Request volume is unknown/i)
    expect(screen.getByTestId('lifecycle-strip')).toHaveTextContent('The total includes published resources.')
    expect(screen.getByTestId('overview-convergence')).toHaveTextContent(/Gateway Convergence/i)
    expect(screen.getByTestId('policy-guide')).toBeInTheDocument()
    expect(screen.queryByTestId('telemetry-kpis')).not.toBeInTheDocument()
    expect(screen.queryByTestId('overview-charts')).not.toBeInTheDocument()
    expect(screen.queryByTestId('overview-topn')).not.toBeInTheDocument()
    expect(overviewUrls(urls)).toHaveLength(0)
  })

  it('switches time windows, refreshes manually and refreshes every 30s', async () => {
    const urls: string[] = []
    renderOverview(undefined, urls)
    const user = userEvent.setup()
    await screen.findByTestId('telemetry-kpis')
    const initial = overviewUrls(urls).length

    await user.click(screen.getByTestId('overview-window-7d'))
    await waitFor(() => expect(overviewUrls(urls).length).toBeGreaterThan(initial))
    const last = new URL(overviewUrls(urls).at(-1)!, 'http://dashboard.local')
    const span = Date.parse(last.searchParams.get('to')!) - Date.parse(last.searchParams.get('from')!)
    expect(span).toBe(windowDurationMs('7d'))
    await waitFor(() => expect(screen.getByTestId('kpi-latency')).toHaveTextContent(/Long window: means only/i))

    const beforeManual = overviewUrls(urls).length
    await user.click(screen.getByTestId('overview-refresh'))
    await waitFor(() => expect(overviewUrls(urls).length).toBeGreaterThan(beforeManual))

    vi.useFakeTimers()
    fireEvent.click(screen.getByTestId('overview-auto-refresh'))
    const beforeTick = overviewUrls(urls).length
    await act(async () => { vi.advanceTimersByTime(30_000) })
    expect(overviewUrls(urls).length).toBeGreaterThan(beforeTick)
  })

  it('turns Top-N bars into pre-filled logs deep links', async () => {
    const { onOpenView } = renderOverview()
    const user = userEvent.setup()
    await screen.findByTestId('top-models-row-0')
    await user.click(screen.getByTestId('top-models-row-0'))
    expect(onOpenView).toHaveBeenCalledWith('logs', { routeKey: 'demo-model' })
    await user.click(screen.getByTestId('top-subjects-row-0'))
    expect(onOpenView).toHaveBeenCalledWith('logs', { subject: 'demo-app' })
    await user.click(screen.getByTestId('top-pools-row-0'))
    expect(onOpenView).toHaveBeenCalledWith('logs', { poolId: 'gpu-pool' })
  })

  it('applies the namespace context to overview queries', async () => {
    const urls: string[] = []
    const client = makeClient(undefined, urls)
    const user = userEvent.setup()
    render(
      <OverviewPage
        client={client}
        resources={resources}
        status={status}
        namespace="default"
        onOpenView={vi.fn()}
        onWizard={vi.fn()}
      />,
    )
    await screen.findByTestId('telemetry-kpis')
    expect(screen.getByTestId('overview-namespace')).toHaveValue('default')
    await waitFor(() => {
      expect(new URL(overviewUrls(urls).at(-1)!, 'http://x').searchParams.get('namespace')).toBe('default')
    })
    await user.clear(screen.getByTestId('overview-namespace'))
    await user.type(screen.getByTestId('overview-namespace'), 'team-a')
    await user.click(screen.getByTestId('overview-apply-namespace'))
    await waitFor(() => {
      expect(new URL(overviewUrls(urls).at(-1)!, 'http://x').searchParams.get('namespace')).toBe('team-a')
    })
  })
})

describe('Request logs', () => {
  it('backfills deep-link initialFilter and sends every filter parameter', async () => {
    const urls: string[] = []
    const client = makeClient(undefined, urls)
    const user = userEvent.setup()
    render(
      <LogsPage
        client={client}
        namespace="default"
        initialFilter={{ routeKey: 'demo-model', subject: 'demo-app' }}
      />,
    )
    await screen.findByTestId('request-logs')
    await waitFor(() => expect(logUrls(urls).length).toBeGreaterThan(0))
    const first = new URL(logUrls(urls)[0], 'http://x').searchParams
    expect(first.get('routeKey')).toBe('demo-model')
    expect(first.get('subject')).toBe('demo-app')
    expect(first.get('namespace')).toBe('default')
    expect(screen.getByTestId('logs-filter-route')).toHaveValue('demo-model')
    expect(screen.getByTestId('logs-filter-subject')).toHaveValue('demo-app')
    expect(screen.getByTestId('logs-filter-namespace')).toHaveValue('default')

    await user.selectOptions(screen.getByTestId('logs-window'), '7d')
    await user.type(screen.getByTestId('logs-filter-pool'), 'gpu-pool')
    await user.selectOptions(screen.getByTestId('logs-filter-operation'), 'openai.chat')
    await user.selectOptions(screen.getByTestId('logs-filter-status'), '2xx')
    await user.type(screen.getByTestId('logs-filter-request-id'), 'req-demo-0106')
    await user.click(screen.getByTestId('logs-apply'))

    await waitFor(() => {
      const params = new URL(logUrls(urls).at(-1)!, 'http://x').searchParams
      expect(params.get('from')).toBeTruthy()
      expect(params.get('to')).toBeTruthy()
      expect(params.get('namespace')).toBe('default')
      expect(params.get('routeKey')).toBe('demo-model')
      expect(params.get('poolId')).toBe('gpu-pool')
      expect(params.get('subject')).toBe('demo-app')
      expect(params.get('operationId')).toBe('openai.chat')
      expect(params.get('statusClass')).toBe('2xx')
      expect(params.get('requestId')).toBe('req-demo-0106')
      expect(params.get('limit')).toBe('50')
    })
    const row = await screen.findByTestId('log-row-106')
    expect(row).toHaveTextContent('openai.chat')
    expect(row).toHaveTextContent('120 ms')
    expect(row).toHaveTextContent('840 ms')
    expect(screen.getByTestId('log-tokens-106')).toHaveTextContent(/in 12 \/ out 48/)
    expect(screen.queryByTestId('log-failover-106')).not.toBeInTheDocument()
  })

  it('shows grey missing token dashes, failover badges, cursor paging and the drawer', async () => {
    const state = createDefaultFixtureState()
    state.telemetryLogs = createDemoTelemetryLogs()
    // Six demo rows with a small page size injected through fetch override.
    const fixtureFetch = createAdminFixtureFetch(state)
    const urls: string[] = []
    const client = new AdminClient({
      getToken: () => 'test-token',
      fetchImpl: async (input, init) => {
        const url = String(input)
        urls.push(url)
        if (url.includes('/telemetry/logs') && !url.includes('cursor=')) {
          return fixtureFetch(url.replace('limit=50', 'limit=3'), init)
        }
        return fixtureFetch(input, init)
      },
    })
    const user = userEvent.setup()
    render(<LogsPage client={client} />)
    expect(await screen.findByTestId('log-row-106')).toBeInTheDocument()
    expect(screen.getByTestId('logs-next-page')).toBeInTheDocument()
    await user.selectOptions(screen.getByTestId('logs-window'), '1h')
    await user.selectOptions(screen.getByTestId('logs-filter-operation'), 'openai.chat')
    await user.click(screen.getByTestId('logs-next-page'))
    const [first, second] = logUrls(urls).map(url => new URL(url, 'http://localhost').searchParams)
    expect(second.get('from')).toBe(first.get('from'))
    expect(second.get('to')).toBe(first.get('to'))
    expect(second.has('operationId')).toBe(false)
    const failover = await screen.findByTestId('log-failover-102')
    expect(failover).toHaveTextContent('Failover x3')
    expect(screen.getByTestId('log-row-102')).toHaveTextContent('upstream_unavailable')
    expect(screen.getByTestId('log-tokens-102')).toHaveAttribute('title', 'Upstream did not report usage; no token estimate is recorded.')
    expect(within(screen.getByTestId('log-tokens-102')).getAllByText('-')).toHaveLength(2)
    expect(logUrls(urls).some((url) => url.includes('cursor=104'))).toBe(true)

    await user.click(screen.getByTestId('log-row-102'))
    expect(await screen.findByTestId('request-log-drawer')).toBeInTheDocument()
    expect(screen.getByTestId('failure-diagnostics')).toBeInTheDocument()
    expect(screen.getByTestId('log-row-102')).toHaveTextContent('gpu-pool')
  })

  it('prefills logs filters from the drawer without stacking overlays', async () => {
    const urls: string[] = []
    const user = userEvent.setup()
    render(<LogsPage client={makeClient(undefined, urls)} />)
    const row = await screen.findByTestId('log-row-106')
    within(row).getByRole('button', { name: /Request detail/ }).focus()
    await user.keyboard('{Enter}')
    expect(await screen.findByTestId('request-log-drawer')).toBeInTheDocument()
    await user.click(screen.getAllByRole('button', { name: 'Filter logs' })[0])
    await waitFor(() => {
      expect(screen.queryByTestId('request-log-drawer')).not.toBeInTheDocument()
      expect(new URL(logUrls(urls).at(-1)!, 'http://x').searchParams.get('routeKey')).toBe('demo-model')
    })
  })

  it('shows the degraded message without calling the logs endpoint when disabled', async () => {
    const state = createDefaultFixtureState({ telemetryEnabled: false })
    const urls: string[] = []
    render(<LogsPage client={makeClient(state, urls)} />)
    expect(await screen.findByTestId('logs-disabled')).toHaveTextContent(/Request volume is unknown/i)
    expect(logUrls(urls)).toHaveLength(0)
  })
})

describe('Request log drawer', () => {
  const rows = createDemoTelemetryLogs()
  const byId = (id: number) => rows.find((row) => row.id === id)!

  const usageStates = [
    [106, 'reported', '12'],
    [105, 'partial', '30'],
    [103, 'missing', '-'],
    [104, 'not applicable', '-'],
  ] as const

  it.each(usageStates)('renders authoritative usage state %s', (id, label, input) => {
    render(<RequestLogDrawer row={byId(id)} onClose={vi.fn()} />)
    expect(screen.getByTestId('usage-availability')).toHaveTextContent(label)
    const card = screen.getByTestId('usage-card')
    expect(card).toHaveTextContent(input)
    expect(card).toHaveTextContent(/never billed/i)
    expect(screen.getByTestId('request-lifecycle')).toBeInTheDocument()
    expect(screen.getByTestId('request-meta')).not.toHaveTextContent('dp-1')
    expect(screen.getByTestId('request-meta')).toHaveTextContent('http')
    expect(screen.queryByText('Authorization')).not.toBeInTheDocument()
  })

  it('hides failure diagnostics for completed single-attempt requests', () => {
    render(<RequestLogDrawer row={byId(106)} onClose={vi.fn()} />)
    expect(screen.queryByTestId('failure-diagnostics')).not.toBeInTheDocument()
    expect(screen.queryByTestId('attempts-summary')).not.toBeInTheDocument()
  })

  it('classifies failure kind, attempts summary and bounded attempt failures', () => {
    render(<RequestLogDrawer row={byId(102)} onClose={vi.fn()} />)
    const diagnostics = screen.getByTestId('failure-diagnostics')
    expect(diagnostics).toHaveTextContent('upstream_unavailable')
    expect(within(diagnostics).getAllByText('upstream_unavailable').length).toBeGreaterThan(0)
    expect(screen.getByTestId('attempts-summary')).toHaveTextContent('Failed attempts: 2')
    expect(screen.getByTestId('attempts-summary')).toHaveTextContent(/upstream_unavailable, timeout/)
    const failures = screen.getByTestId('attempt-failures')
    expect(within(failures).getAllByRole('listitem')).toHaveLength(2)
    expect(failures).toHaveTextContent('gpu-pool')
    expect(failures).toHaveTextContent('timeout')
  })

  it('copies the request id with one click', async () => {
    const user = userEvent.setup()
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } })
    render(<RequestLogDrawer row={byId(106)} onClose={vi.fn()} />)
    await user.click(screen.getByTestId('copy-request-id'))
    expect(writeText).toHaveBeenCalledWith('req-demo-0106')
    expect(screen.getByTestId('copy-request-id')).toHaveTextContent('Copied')
  })
})

describe('Telemetry helpers', () => {
  it('derives RFC3339 bounds, buckets and deep links', () => {
    const bounds = windowBounds('24h', 1_700_000_000_000)
    expect(Date.parse(bounds.to) - Date.parse(bounds.from)).toBe(windowDurationMs('24h'))
    expect(bucketMs('1h')).toBe(60_000)
    expect(bucketMs('30d')).toBe(86_400_000)
    expect(logsDeepLinkFilter('poolId', ' gpu-pool ')).toEqual({ poolId: 'gpu-pool' })
    expect(topEntryName({ key: 'mock-gpt', requests: 12 })).toBe('mock-gpt')
    expect(formatLogsDeepLink({ routeKey: 'demo-model', subject: 'demo-app' }))
      .toBe('#/logs?routeKey=demo-model&subject=demo-app')
  })

  it('parses bounded attempt failures and explains authoritative usage states', () => {
    expect(parseAttemptFailures('[{"poolId":"gpu-pool","failureKind":"timeout"}]'))
      .toEqual([{ poolId: 'gpu-pool', failureKind: 'timeout' }])
    expect(parseAttemptFailures('not json')).toEqual([])
    expect(usageAvailabilityTitle('partial')).toMatch(/not estimated/i)
    expect(usageAvailabilityTitle('missing')).toMatch(/no token estimate/i)
    expect(usageAvailabilityTitle('unknown')).toMatch(/no token estimate/i)
  })
})

describe('Fixture demo data and client contract', () => {
  it('serves enabled status, overview, logs, caller key stats and operationId filters', async () => {
    const client = makeClient()
    expect(await client.getTelemetryStatus()).toMatchObject({ enabled: true, driver: 'sqlite' })

    const bounds = windowBounds('24h')
    const overview = await client.getTelemetryOverview({ from: bounds.from, to: bounds.to })
    expect(overview.latency?.exact).toBe(true)
    expect(overview.latency?.sampleSize).toBeGreaterThan(0)
    expect(overview.timeseries?.length).toBeGreaterThan(0)
    expect(overview.topModels?.length).toBeGreaterThan(0)
    expect(overview.topSubjects?.length).toBeGreaterThan(0)
    expect(overview.topPools?.length).toBeGreaterThan(0)

    const long = await client.getTelemetryOverview({ from: windowBounds('7d').from, to: windowBounds('7d').to })
    expect(long.latency).toBeUndefined()

    const page = await client.listTelemetryLogs({ limit: 50 })
    expect(page.items.length).toBeGreaterThanOrEqual(6)
    expect(page.items.find((row) => row.id === 106)).toMatchObject({
      listener: 'http',
      usageSemantics: 'cumulative',
      usageAvailability: 'reported',
    })
    expect(page.items.find((row) => row.id === 102)?.attemptsSummary?.failureCount).toBe(2)
    expect(page.items.find((row) => row.id === 102)?.attemptFailures).toContain('failureKind')

    const filtered = await client.listTelemetryLogs({ operationId: 'openai.responses' })
    expect(filtered.items.length).toBeGreaterThan(0)
    expect(filtered.items.every((row) => row.operationId === 'openai.responses')).toBe(true)
    const byRequest = await client.listTelemetryLogs({ requestId: 'req-demo-0106' })
    expect(byRequest.items).toHaveLength(1)
    const stats = await client.getTelemetryCallerKeyStats({ namespace: 'default', window: '24h' })
    expect(stats.window).toBe('24h')
    expect(stats.items).toEqual(DEMO_TELEMETRY_CALLER_KEY_STATS)
  })

  it('does not persist any secret while telemetry views load', async () => {
    const client = makeClient()
    render(
      <>
        <OverviewPage client={client} resources={resources} status={status} onOpenView={vi.fn()} onWizard={vi.fn()} />
        <LogsPage client={client} />
      </>,
    )
    await screen.findByTestId('telemetry-kpis')
    expect(await screen.findByTestId('log-row-106')).toBeInTheDocument()
    expect(localStorage.length).toBe(0)
    expect(sessionStorage.length).toBe(0)
    expect(() => assertNoSecretPersistence(localStorage)).not.toThrow()
    expect(() => assertNoSecretPersistence(sessionStorage)).not.toThrow()
  })
})

describe('telemetry access changes', () => {
  it('ignores a late page after switching to a denied namespace', async () => {
    const client = makeClient()
    const stale = await client.listTelemetryLogs()
    let resolve!: (value: typeof stale) => void
    const pending = new Promise<typeof stale>((done) => { resolve = done })
    const logs = vi.spyOn(client, 'listTelemetryLogs').mockReturnValueOnce(pending)
      .mockRejectedValueOnce(new AdminAPIError({ code: 'forbidden', status: 403, message: 'private' }))
    const page = render(<LogsPage client={client} namespace="first" />)
    await waitFor(() => expect(logs).toHaveBeenCalledTimes(1))
    page.rerender(<LogsPage client={client} namespace="second" />)
    expect(await screen.findByRole('alert')).toHaveTextContent('Access denied')
    await act(async () => { resolve(stale) })
    expect(screen.queryByTestId('log-row-106')).toBeNull()
    expect(screen.queryByText(/private|No records returned/)).toBeNull()
  })

  it('removes overview totals on refresh when the query is unavailable', async () => {
    const { client } = renderOverview()
    await screen.findByTestId('telemetry-kpis')
    vi.spyOn(client, 'getTelemetryOverview').mockRejectedValueOnce(
      new AdminAPIError({ code: 'unavailable', status: 503, message: 'private' }))
    fireEvent.click(screen.getByTestId('overview-refresh'))
    expect(await screen.findByRole('alert')).toHaveTextContent('Query unavailable')
    expect(screen.queryByTestId('telemetry-kpis')).toBeNull()
    expect(screen.queryByTestId('telemetry-disabled')).toBeNull()
  })
})
