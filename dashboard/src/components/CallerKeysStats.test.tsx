import { fixtureCapabilities } from '../api/fixture'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { CallerKeysPanel } from './CallerKeysPanel'
import { AdminAPIError, type AdminClient } from '../api/client'
import type { CallerKey } from '../api/types'

const keys: CallerKey[] = [
  {
    meta: { namespace: 'default', name: 'team-shared', revision: '1', source: { kind: 'api' } },
    spec: { subject: 'team-shared', enabled: true },
  },
]

function statsClient(day: unknown[], week: unknown[] = []): AdminClient {
  return {
    getCapabilities: async () => fixtureCapabilities(),
    getTelemetryCallerKeyStats: vi.fn(async ({ window }: { window?: string } = {}) => ({
      window: window ?? '24h',
      items: window === '7d' ? week : day,
    })),
  } as unknown as AdminClient
}

function renderPanel(client: AdminClient) {
  return render(
    <CallerKeysPanel
      callerKeys={keys}
      namespaces={['default']}
      entriesByNamespace={{ default: ['chat'] }}
      knownModels={['demo-model']}
      refreshing={false}
      onRefresh={vi.fn()}
      onSave={vi.fn()}
      onDelete={vi.fn()}
      client={client}
    />,
  )
}

describe('Caller API key read-only stats', () => {
  it('adds 24h / 7d requests, tokens, and last active columns keyed by subject', async () => {
    const client = statsClient(
      [{ subject: 'team-shared', requests: 12, totalTokens: 340, lastSeenAt: '2026-12-12T09:41:00Z' }],
      [{ subject: 'team-shared', requests: 90, totalTokens: 2400, lastSeenAt: '2026-12-12T09:41:00Z' }],
    )
    renderPanel(client)
    const cell = await screen.findByTestId('caller-key-stats-team-shared')
    await waitFor(() => expect(cell).toHaveTextContent('24h: 12 req'))
    expect(cell).toHaveTextContent('340 tokens')
    expect(cell).toHaveTextContent('7d: 90 req')
    expect(cell).toHaveTextContent('2,400 tokens')
    expect(cell).toHaveTextContent('Last active:')
    expect(cell).not.toHaveTextContent('Last active: -')
    expect(screen.getByTestId('caller-key-stats-note')).toHaveTextContent('read-only telemetry rollups')
    expect(client.getTelemetryCallerKeyStats).toHaveBeenCalledWith({ namespace: 'default', window: '24h' })
    expect(client.getTelemetryCallerKeyStats).toHaveBeenCalledWith({ namespace: 'default', window: '7d' })
  })

  it('isolates equal subject names across namespaces', async () => {
    const client = statsClient([])
    vi.mocked(client.getTelemetryCallerKeyStats).mockImplementation(async (query) => ({
      window: query?.window ?? '24h',
      items: [{ subject: 'team-shared', requests: query?.namespace === 'default' ? 11 : 29 }],
    }))
    const other = { ...keys[0], meta: { ...keys[0].meta, name: 'other-key', namespace: 'other' } }
    render(<CallerKeysPanel callerKeys={[...keys, other]} namespaces={['default', 'other']}
      entriesByNamespace={{}} knownModels={[]} refreshing={false} onRefresh={vi.fn()}
      onSave={vi.fn()} onDelete={vi.fn()} client={client} />)
    await waitFor(() => expect(screen.getByTestId('caller-key-stats-other-key')).toHaveTextContent('29 req'))
    expect(screen.getByTestId('caller-key-stats-team-shared')).toHaveTextContent('11 req')
  })

  it('clears subject data on denied access', async () => {
    const client = statsClient([{ subject: 'team-shared', requests: 123 }])
    renderPanel(client)
    const cell = await screen.findByTestId('caller-key-stats-team-shared')
    await waitFor(() => expect(cell).toHaveTextContent('123 req'))
    vi.mocked(client.getTelemetryCallerKeyStats).mockRejectedValueOnce(
      new AdminAPIError({ code: 'forbidden', status: 403, message: 'private' }))
    await userEvent.click(screen.getByRole('button', { name: /refresh/i }))
    await waitFor(() => expect(cell).toHaveTextContent('Access denied'))
    expect(cell).not.toHaveTextContent(/123|private/)
  })

  it('keeps create, toggle, and delete row actions intact with stats enabled', async () => {
    const user = userEvent.setup()
    const onSave = vi.fn().mockResolvedValue({ ...keys[0], meta: { ...keys[0].meta, revision: '2' } })
    const client = statsClient([])
    render(
      <CallerKeysPanel
        callerKeys={keys}
        namespaces={['default']}
        entriesByNamespace={{ default: ['chat'] }}
        knownModels={[]}
        refreshing={false}
        onRefresh={vi.fn()}
        onSave={onSave}
        onDelete={vi.fn()}
        client={client}
      />,
    )
    await screen.findByTestId('caller-key-stats-team-shared')
    await user.click(screen.getByTestId('toggle-caller-key-team-shared'))
    await waitFor(() => expect(onSave).toHaveBeenCalledWith('default', 'team-shared', expect.objectContaining({ enabled: false }), '1'))
    await user.click(screen.getByTestId('new-caller-key'))
    expect(screen.getByTestId('caller-key-dialog')).toBeInTheDocument()
    expect(screen.getByTestId('delete-caller-key-team-shared')).toBeInTheDocument()
  })
})

it('keeps partial windows distinct and applies group and namespace without operationId', async () => {
  const client = statsClient([])
  vi.mocked(client.getTelemetryCallerKeyStats).mockImplementation(async (query) => {
    if (query?.window === '24h') throw new AdminAPIError({ code: 'unavailable', status: 503, message: 'private' })
    return { window: '7d', items: [{ subject: 'team-shared', requests: 37 }] }
  })
  renderPanel(client)
  await userEvent.type(screen.getByTestId('stats-group'), 'east')
  await userEvent.click(screen.getByTestId('stats-apply'))
  const cell = screen.getByTestId('caller-key-stats-team-shared')
  await waitFor(() => expect(cell).toHaveTextContent(/24h: Query unavailable.*7d: 37 req/))
  expect(cell).not.toHaveTextContent(/private|0 req/)
  for (const window of ['24h', '7d']) {
    expect(client.getTelemetryCallerKeyStats).toHaveBeenCalledWith({ namespace: 'default', releaseGroup: 'east', window })
  }
})

it.each([
  [{ enabled: false, filters: [] }, 'Request volume is unknown'],
  [{ enabled: false, actions: [] }, 'Access denied'],
  [{ enabled: null }, 'Collection state unknown'],
])('skips both usage windows when access is unavailable %j', async (facts, message) => {
  const client = statsClient([])
  const access = fixtureCapabilities()
  Object.assign(access.features['telemetry.callerKeyStats'], facts)
  vi.spyOn(client, 'getCapabilities').mockResolvedValue(access)
  renderPanel(client)
  const cell = screen.getByTestId('caller-key-stats-team-shared')
  await waitFor(() => expect(cell).toHaveTextContent(message))
  expect(cell).not.toHaveTextContent('0 req')
  expect(client.getTelemetryCallerKeyStats).not.toHaveBeenCalled()
})
