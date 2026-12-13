import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { CallerKeysPanel } from './CallerKeysPanel'
import type { AdminClient } from '../api/client'
import type { CallerKey } from '../api/types'

const keys: CallerKey[] = [
  {
    meta: { namespace: 'default', name: 'team-shared', revision: '1', source: { kind: 'api' } },
    spec: { subject: 'team-shared', enabled: true },
  },
]

function statsClient(day: unknown[], week: unknown[] = []): AdminClient {
  return {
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
    expect(client.getTelemetryCallerKeyStats).toHaveBeenCalledWith({ window: '24h' })
    expect(client.getTelemetryCallerKeyStats).toHaveBeenCalledWith({ window: '7d' })
  })

  it('shows - for missing data or insufficient permissions', async () => {
    const client = {
      getTelemetryCallerKeyStats: vi.fn().mockRejectedValue(new Error('Forbidden')),
    } as unknown as AdminClient
    renderPanel(client)
    const cell = await screen.findByTestId('caller-key-stats-team-shared')
    expect(cell).toHaveTextContent('24h: - req')
    expect(cell).toHaveTextContent('7d: - req')
    expect(cell).toHaveTextContent('Last active: -')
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
