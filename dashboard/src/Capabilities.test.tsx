import { LocaleProvider, LOCALE_STORAGE_KEY } from './i18n'
import { act, cleanup, fireEvent, render, screen, within, waitFor } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import App from './App'
import { AdminClient } from './api/client'
import { createAdminFixtureFetch, createDefaultFixtureState, fixtureCapabilities } from './api/fixture'
import { denied, expired, telemetryState } from './lib/capabilities'
import { LogsPage } from './pages/LogsPage'

function harness(intercept?: (url: URL) => Response | Promise<Response> | undefined) {
  const state = createDefaultFixtureState()
  const view = fixtureCapabilities()
  state.capabilities = view
  const urls: URL[] = []
  const fixture = createAdminFixtureFetch(state)
  const fetchImpl: typeof fetch = async (input, init) => {
    const url = new URL(String(input), 'http://localhost')
    urls.push(url)
    return intercept?.(url) ?? fixture(input, init)
  }
  function open(hash: string) {
    window.history.replaceState(null, '', hash)
    render(<App useFixture fetchImpl={fetchImpl} />)
    fireEvent.change(screen.getByTestId('token-input'), { target: { value: 'test-token' } })
    fireEvent.click(screen.getByRole('button', { name: /sign in|登录/i }))
  }
  const client = new AdminClient({ getToken: () => 'test-token', fetchImpl })
  return { urls, view, client, open, queries: () => urls.filter((url) => url.pathname.endsWith('/logs')) }
}

it.each([
  [{ enabled: null }, 'Collection state unknown'],
  [{ applied: false }, 'not applied'],
  [{ queryable: false }, 'Query unavailable'],
  [{ queryable: null }, 'Query support unknown'],
  [{ supported: null }, 'Support unknown'],
  [{ supported: false }, 'unsupported'],
])('does not query an unproven log capability %j', async (facts, message) => {
  const { client, view, queries } = harness()
  Object.assign(view.features['telemetry.logs'], facts)
  render(<LogsPage client={client} />)
  expect(await screen.findByTestId('logs-disabled')).toHaveTextContent(message)
  expect(queries()).toHaveLength(0)
})

it('checks scope before exposing export, coverage or source evidence', () => {
  const view = fixtureCapabilities(false)
  Object.assign(view.features['observer.export'], { supported: true, enabled: true, applied: true })
  const feature = view.features['telemetry.logs']
  const read = () => telemetryState(view, 'telemetry.logs', {})
  expect(read().issue).toContain('Export only')
  Object.assign(feature, { allNamespaces: false, namespaces: ['blue'] })
  expect(read()).toEqual({ issue: denied })
  Object.assign(feature, { allNamespaces: true, enabled: true, applied: true, queryable: true,
    coverage: 'partial', reason: 'delayed', dropped: 2, watermark: view.asOf })
  expect(read().note).toMatch(/delayed.*Partial.*Dropped events: 2.*Reported through/)
  expect(read().complete).toBe(false)
  feature.applied = null
  expect(read().issue).toBeUndefined()
  expect(read().note).toContain('Application state unknown')
  view.expiresAt = view.asOf
  expect(read()).toEqual({ issue: expired })
})

it('opens only the permitted log deep link, blocks cross-group queries and clears on 401', async () => {
  let unauthorized = false
  const { open, view, urls, queries } = harness((url) =>
    unauthorized && url.pathname.endsWith('/logs') ? new Response('', { status: 401 }) : undefined)
  const feature = view.features['telemetry.logs']
  view.features = { 'telemetry.logs': { ...feature, allNamespaces: false, namespaces: ['default'],
    allReleaseGroups: false, releaseGroups: ['default'] } }
  open('#/logs?releaseGroup=default&namespace=default&operationId=openai.chat')
  await screen.findByTestId('log-row-106')
  expect(urls.every((url) => /\/(capabilities|logs)$/.test(url.pathname))).toBe(true)
  expect(queries()[0].searchParams.get('operationId')).toBe('openai.chat')
  const group = screen.getByTestId('logs-filter-group')
  fireEvent.change(group, { target: { value: 'private' } })
  expect(screen.getByTestId('log-row-106')).toBeVisible()
  fireEvent.click(screen.getByTestId('logs-apply'))
  await screen.findByText(denied)
  expect(screen.queryByTestId('log-row-106')).toBeNull()
  expect(queries()).toHaveLength(1)
  expect(location.hash).toContain('releaseGroup=private')
  unauthorized = true
  fireEvent.change(group, { target: { value: 'default' } })
  fireEvent.click(screen.getByTestId('logs-apply'))
  await screen.findByTestId('token-input')
  expect(location.hash).toBe('')
})

it('isolates status, snapshot and catalog failures and retries only the selected card', async () => {
  const { open, urls } = harness(({ pathname }) => {
    const code = ({ status: 501, snapshot: 403, plugins: 503 } as Record<string, number>)[pathname.split('/').pop()!]
    if (code) return Response.json({ code: 'unavailable', message: 'private-marker' }, { status: code })
  })
  open('#/overview')
  await screen.findByTestId('telemetry-kpis')
  await screen.findByText(/Gateway status.*unsupported/)
  await screen.findByText(/Configuration.*Access denied/)
  expect(document.body).not.toHaveTextContent('private-marker')
  urls.length = 0
  fireEvent.click(screen.getByText('Retry plugin catalog'))
  await waitFor(() => expect(urls.map((url) => url.pathname)).toEqual(['/admin/v1/plugins']))
})

it('restarts pagination on source change and ignores a late previous group', async () => {
  let resolve!: (res: Response) => void
  const { view, client, queries } = harness((url) => {
    if (!url.pathname.endsWith('/logs')) return
    if (url.searchParams.get('releaseGroup') === 'slow') return new Promise((done) => { resolve = done })
    return Response.json({ items: [], nextCursor: 123 })
  })
  const { rerender } = render(<LogsPage client={client} initialFilter={{ releaseGroup: 'slow' }} />)
  await waitFor(() => expect(queries()).toHaveLength(1))
  rerender(<LogsPage client={client} initialFilter={{ releaseGroup: 'new' }} />)
  fireEvent.click(await screen.findByTestId('logs-next-page'))
  await waitFor(() => expect(queries()[2]?.searchParams.get('cursor')).toBe('123'))
  expect(queries()[2].searchParams.get('from')).toBe(queries()[1].searchParams.get('from'))
  view.features['telemetry.logs'].sourceVersion = 'v2'
  fireEvent.click(await screen.findByTestId('logs-next-page'))
  await waitFor(() => expect(queries()).toHaveLength(4))
  expect(queries()[3].searchParams.has('cursor')).toBe(false)
  await act(async () => resolve(Response.json({ items: [{ id: 432, requestId: 'private-marker' }] })))
  expect(screen.queryByTestId('log-row-432')).toBeNull()
})

it('revalidates before probing and never sends a revoked action', async () => {
  const { client, view, urls } = harness()
  const scoped = client.forSession(fixtureCapabilities(), vi.fn(), () => true)
  delete view.features['diagnostics.probe']
  await expect(scoped.probeUpstream('default', { poolName: 'demo' })).rejects.toMatchObject({ status: 403 })
  expect(urls.map((url) => url.pathname)).toEqual(['/admin/v1/capabilities'])
})

it('opens subject-only stats without a snapshot or key metadata and pins both windows to the deep link', async () => {
  const { open, view, urls } = harness()
  const key = 'telemetry.callerKeyStats'
  view.features = { [key]: { ...view.features[key], allNamespaces: false, namespaces: ['blue'],
    allReleaseGroups: false, releaseGroups: ['east'] } }
  open('#/caller-keys?releaseGroup=east&namespace=blue')
  await screen.findByText('demo-app')
  expect(urls.every((url) => /\/(capabilities|stats)$/.test(url.pathname))).toBe(true)
  const queries = urls.filter((url) => url.pathname.endsWith('/stats'))
  expect(queries.map((url) => url.searchParams.get('window')).sort()).toEqual(['24h', '7d'])
  for (const url of queries) {
    expect(url.searchParams.get('releaseGroup')).toBe('east')
    expect(url.searchParams.get('namespace')).toBe('blue')
    expect(url.searchParams.has('operationId')).toBe(false)
  }
})

it('drops the workspace when a fresh grant omits the current feature', async () => {
  const { open, view, queries } = harness()
  open('#/logs')
  await screen.findByTestId('log-row-106')
  view.features = {}
  fireEvent.click(screen.getByTestId('logs-apply'))
  await screen.findByText(denied)
  expect(screen.queryByTestId('log-row-106')).toBeNull()
  expect(queries()).toHaveLength(1)
  expect(document.body).not.toHaveTextContent(/Export only|Collection state|Application state/)
})

it('does not turn an empty database into evidence of zero traffic', async () => {
  const { open } = harness((url) => url.pathname.endsWith('/overview')
    ? Response.json({ summary: { totalRequests: 0, totalTokens: 0 } }) : undefined)
  open('#/overview')
  await screen.findByText(/No records returned. Request volume is unknown/)
  expect(screen.queryByTestId('kpi-requests')).toBeNull()
})

it.each(['en', 'zh-CN'])('opens offline Core help without requesting data (%s)', async (locale) => {
  localStorage.setItem('inferbraid.ui.locale', locale)
  const { open, urls } = harness()
  open('#/overview')
  const summary = await screen.findByText(locale === 'en' ? 'Core version help' : 'Core 版本帮助')
  const before = urls.length
  fireEvent.click(summary)
  const details = summary.closest('details')!
  expect(details.open).toBe(true)
  expect(details).toHaveTextContent(locale === 'en' ? 'docs/core-candidate.md' : 'docs/core-candidate.zh-CN.md')
  expect(details).toHaveTextContent(locale === 'en'
    ? 'This version was tested only with mock engines. Production acceptance is pending.'
    : '本版仅使用模拟引擎验证，尚未完成生产验收。')
  expect(details).toHaveTextContent(locale === 'en' ? 'permissions' : '权限')
  expect(details.querySelector('a')).toBeNull()
  expect(urls).toHaveLength(before)
  localStorage.removeItem('inferbraid.ui.locale')
})

it.each([
  [true, true, '仅导出'],
  [true, false, '内置请求监控已关闭'],
  [false, true, '没有此范围的访问权限'],
] as const)('distinguishes disabled collection and scoped export (%s, %s)', async (read, exportAllowed, message) => {
  const { client, view, queries } = harness()
  const logs = view.features['telemetry.logs']
  Object.assign(logs, { enabled: false, filters: [], actions: read ? logs.actions : [] })
  Object.assign(view.features['observer.export'], {
    enabled: true, applied: true, supported: true, actions: exportAllowed ? ['telemetry.export'] : [],
  })
  localStorage.setItem(LOCALE_STORAGE_KEY, 'zh-CN')
  try {
    render(<LocaleProvider><LogsPage client={client} /></LocaleProvider>)
    await screen.findByText(new RegExp(message))
    if (!read || !exportAllowed) expect(document.body).not.toHaveTextContent('仅导出')
    expect(screen.queryByRole('alert')).toBeNull()
    expect(queries()).toHaveLength(0)
  } finally {
    localStorage.removeItem(LOCALE_STORAGE_KEY)
  }
})

it('restores the applied window through history without duplicate log requests', async () => {
  const { open, queries } = harness()
  open('#/logs')
  await screen.findByTestId('log-row-106')
  const select = screen.getByTestId('logs-window')
  fireEvent.change(select, { target: { value: '1h' } })
  fireEvent.click(screen.getByTestId('logs-apply'))
  await screen.findByTestId('log-row-106')
  expect(location.hash).toBe('#/logs?window=1h')
  window.history.back()
  await waitFor(() => expect(select).toHaveValue('24h'))
  await screen.findByTestId('log-row-106')
  window.history.forward()
  await waitFor(() => expect(select).toHaveValue('1h'))
  await screen.findByTestId('log-row-106')
  expect(queries().map(({ searchParams: p }) =>
    Date.parse(p.get('to')!) - Date.parse(p.get('from')!))).toEqual([24, 1, 24, 1].map(h => h * 3600000))
})

it.each(['openai.embeddings', 'vendor.custom'])('shows and queries the linked operation %s and exact bounds', async operationId => {
  const { open, queries } = harness()
  const from = '2026-01-01T00:00:00.123456789Z'
  const to = '2026-01-02T01:00:00+01:00'
  open('#/logs?' + new URLSearchParams({ from, to, operationId }))
  await waitFor(() => expect(queries()).toHaveLength(1))
  expect(screen.getByTestId('logs-filter-operation')).toHaveValue(operationId)
  expect(Object.fromEntries(queries()[0].searchParams)).toMatchObject({ from, to, operationId })
  expect(screen.getByTestId('logs-window')).toHaveTextContent(from)
})

it.each(['window=no', 'window=1h&window=24h', 'window=1h&from=2026-01-01T00:00:00Z', 'from=', 'to=bad', 'from=2026-02-30T00:00:00Z&to=2026-03-04T00:00:00Z',
  'from=2026-01-01T00:00:00Z&to=2026-02-01T00:00:00Z',
  'from=2026-01-01T00:00:00Z&to=2026-01-01T00:00:00Z'])('blocks invalid log ranges %s', async query => {
  const { open, queries } = harness()
  open('#/logs?' + query)
  await screen.findByTestId('logs-invalid-range')
  expect(queries()).toHaveLength(0)
})

it('keeps the applied rows and draft across locale changes without fetching', async () => {
  const { open, urls, queries } = harness()
  localStorage.setItem(LOCALE_STORAGE_KEY, 'en')
  open('#/logs')
  await screen.findByTestId('log-row-106')
  const count = urls.length
  const operation = screen.getByTestId('logs-filter-operation')
  fireEvent.change(operation, { target: { value: 'openai.chat' } })
  await act(async () => { fireEvent.click(screen.getByTestId('locale-zh-CN')) })
  localStorage.removeItem(LOCALE_STORAGE_KEY)
  expect(within(screen.getByTestId('logs-controls')).getByText('刷新')).toBeVisible()
  expect(location.hash).toBe('#/logs')
  expect(urls).toHaveLength(count)
  expect(screen.getByTestId('log-row-106')).toBeVisible()
  expect(operation).toHaveValue('openai.chat')
  fireEvent.click(within(screen.getByTestId('logs-controls')).getByText('刷新'))
  await screen.findByTestId('log-row-106')
  expect(queries()[1].searchParams.has('operationId')).toBe(false)
  fireEvent.click(screen.getByTestId('logs-apply'))
  await screen.findByTestId('log-row-106')
  expect(queries()[2].searchParams.get('operationId')).toBe('openai.chat')
})

it('recovers from a broken link and restores a standalone preset on reload', async () => {
  const { open, queries } = harness()
  open('#/logs?window=')
  await screen.findByTestId('logs-invalid-range')
  fireEvent.change(screen.getByTestId('logs-window'), { target: { value: '1h' } })
  fireEvent.click(screen.getByTestId('logs-apply'))
  await screen.findByTestId('log-row-106')
  const hash = location.hash
  cleanup()
  open(hash)
  await screen.findByTestId('log-row-106')
  expect(screen.getByTestId('logs-window')).toHaveValue('1h')
  expect(queries()).toHaveLength(2)
  for (const { searchParams } of queries()) {
    expect(Date.parse(searchParams.get('to')!) - Date.parse(searchParams.get('from')!)).toBe(3600000)
  }
})

it('ignores late results when applying a draft during an active query', async () => {
  const { client } = harness()
  const stale = await client.listTelemetryLogs()
  let resolve!: (value: typeof stale) => void
  const pending = new Promise<typeof stale>(done => { resolve = done })
  const logs = vi.spyOn(client, 'listTelemetryLogs').mockReturnValueOnce(pending)
    .mockResolvedValueOnce({ ...stale, items: [] })
  render(<LogsPage client={client} />)
  await waitFor(() => expect(logs).toHaveBeenCalledTimes(1))
  const operation = screen.getByTestId('logs-filter-operation')
  for (const value of ['gemini.generateContent', 'rerank.v1', 'openai.embeddings']) {
    fireEvent.change(operation, { target: { value } })
    expect(operation).toHaveValue(value)
  }
  fireEvent.click(screen.getByTestId('logs-apply'))
  await waitFor(() => expect(logs).toHaveBeenCalledTimes(2))
  await act(async () => { resolve(stale) })
  expect(screen.queryByTestId('log-row-106')).toBeNull()
})
