import { LocaleProvider, LOCALE_STORAGE_KEY } from './i18n'
import { fireEvent, render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { AdminClient } from './api/client'
import { createDemoTelemetryLogs } from './api/fixture'
import { MemberStatus } from './components/MemberStatus'
import { ExplainPanel } from './components/ExplainPanel'
import { RequestLogDrawer } from './components/RequestLogDrawer'

const privateFields = {
  instanceId: 'private-instance', sessionGeneration: 'private-session', pod: 'private-pod',
  socket: 'private-socket', address: 'private-address', reason: 'private-reason',
}

it('reduces legacy release and status payloads to gateway evidence before rendering', async () => {
  const client = new AdminClient({ fetchImpl: async () => Response.json({
    ...privateFields, id: 'release-a', state: 'Warming', releaseGroup: 'blue',
    releaseGroups: [{ releaseGroup: 'blue', desiredRevision: 'rev-a', converged: false, ...privateFields }],
    members: [{ prepared: true, appliedRevision: 'private-revision', ...privateFields }],
    history: [privateFields], issues: [{ code: 'member_not_applied', message: 'private-message' }],
  }) })
  const release = await client.getRelease('release-a')
  expect(JSON.stringify([release, await client.getStatus()])).not.toContain('private-')
  const { rerender } = render(<MemberStatus release={release} />)
  expect(screen.getByTestId('member-summary')).toHaveTextContent('1/1 prepared')
  expect(document.body).not.toHaveTextContent('private-')
  rerender(<MemberStatus release={{ ...release, memberSummary: undefined, members: [] }} />)
  expect(screen.getByTestId('member-summary')).toHaveTextContent('No member status reported')
  expect(screen.getByTestId('member-summary')).not.toHaveTextContent('0')
})

it('labels a simulated route separately from live chat in Chinese without sending traffic', () => {
  const explain = vi.fn()
  localStorage.setItem(LOCALE_STORAGE_KEY, 'zh-CN')
  try {
    render(<LocaleProvider><ExplainPanel entries={[]} models={[]} onExplain={explain} /></LocaleProvider>)
    expect(screen.getByRole('tab', { name: '实时对话' })).toHaveAttribute('aria-selected', 'false')
    expect(screen.getByRole('button', { name: '模拟路由' })).toBeEnabled()
    expect(document.body).toHaveTextContent('不会向模型发送推理请求')
    expect(explain).not.toHaveBeenCalled()
  } finally {
    localStorage.removeItem(LOCALE_STORAGE_KEY)
  }
})

it('shows only projected Explain stages without the raw JSON, addresses or session data', async () => {
  const payload = { revision: 'rev-a', message: 'private-message', trace: {
    ...privateFields, selected: { poolId: 'blue', endpointGeneration: 'private-generation', ...privateFields },
    events: [{ stage: 'Select', status: 'evaluated', detail: { selectedId: 'blue', ...privateFields } }],
  } }
  const client = new AdminClient({ fetchImpl: async () => Response.json(payload) })
  expect(JSON.stringify(await client.explain({ namespace: 'default', entryId: 'chat', path: '/' }))).not.toContain('private-')
  render(<ExplainPanel entries={[{ namespace: 'default', name: 'chat' }]} models={[]} onExplain={async () => payload} />)
  fireEvent.click(screen.getByRole('button', { name: /run explain/i }))
  expect(await screen.findByTestId('explain-result')).toHaveTextContent('Pool blue')
  expect(document.body).not.toHaveTextContent('private-')
  expect(screen.queryByLabelText('Routing trace JSON')).toBeNull()
})

it('copies only the request ID from a legacy request detail', async () => {
  const writeText = vi.fn()
  const clipboard = Object.getOwnPropertyDescriptor(navigator, 'clipboard')
  Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } })
  try {
    const row = { ...createDemoTelemetryLogs()[0], ...privateFields, requestId: 'request-safe' }
    render(<RequestLogDrawer row={row} onClose={vi.fn()} />)
    fireEvent.click(screen.getByTestId('copy-request-id'))
    await screen.findByText('Copied')
    expect(writeText.mock.calls).toEqual([['request-safe']])
    expect(document.body).not.toHaveTextContent('private-')
  } finally {
    if (clipboard) Object.defineProperty(navigator, 'clipboard', clipboard)
    else Reflect.deleteProperty(navigator, 'clipboard')
  }
})
