import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { AdminClient } from './api/client'
import { createAdminFixtureFetch, createDefaultFixtureState } from './api/fixture'
import type { ListedResource, ProbeUpstreamResponse } from './api/types'
import { ResourceWorkspace } from './components/ResourceWorkspace'
import type { ModelSyncDraft } from './components/pools/ModelSyncDialog'

function row(kind: ListedResource['kind'], name: string, summary: string): ListedResource {
  return {
    kind,
    meta: { namespace: 'default', name, revision: `rev-${name}`, source: { kind: 'api' } },
    summary,
  }
}

const resources = [
  row('pool', 'openai', 'kind=external'),
  row('pool', 'vllm', 'kind=self_hosted'),
  row('entry', 'chat', ''),
  row('route', 'demo-model', 'entry=chat'),
]

function renderWorkspace(overrides: {
  probe?: () => Promise<ProbeUpstreamResponse>
  onSyncModels?: (drafts: ModelSyncDraft[]) => Promise<void>
  client?: boolean
} = {}) {
  const onSyncModels = overrides.onSyncModels ?? vi.fn(async () => {})
  const onProbeUpstream = overrides.probe ?? (async () => ({
    ok: true, probeOrigin: 'control-plane', statusCode: 200, latencyMs: 42,
    models: ['gpt-4o', 'gpt-4o-mini'], modelCount: 2,
  }))
  render(
    <ResourceWorkspace
      view="pool"
      resources={resources}
      status={{ releaseGroups: [] }}
      refreshing={false}
      onRefresh={() => {}}
      onCreate={async () => {}}
      onSelect={() => {}}
      onDeleteRequest={() => {}}
      onOpenView={() => {}}
      loading={false}
      client={overrides.client ? ({} as AdminClient) : undefined}
      onProbeUpstream={async (_ns, _req) => onProbeUpstream()}
      onSyncModels={onSyncModels}
    />,
  )
  return { onSyncModels }
}

describe('pool probe and model sync row actions', () => {
  it('shows probe origin, latency, status and model count, then writes a mapped route batch', async () => {
    const user = userEvent.setup()
    const { onSyncModels } = renderWorkspace()
    expect(screen.getByTestId('probe-pool-openai')).toBeInTheDocument()
    expect(screen.getByTestId('sync-pool-openai')).toBeDisabled()
    await user.click(screen.getByTestId('probe-pool-openai'))
    const inline = await screen.findByTestId('pool-probe-inline-openai')
    expect(inline).toHaveTextContent('probeOrigin: control-plane')
    expect(inline).toHaveTextContent('42 ms')
    expect(inline).toHaveTextContent('200')
    expect(inline).toHaveTextContent('2 models')

    await user.click(screen.getByTestId('sync-pool-openai'))
    const dialog = await screen.findByTestId('model-sync-dialog')
    expect(within(dialog).getByTestId('model-sync-mapping')).toBeInTheDocument()
    await user.selectOptions(within(dialog).getByTestId('field-sync-entry'), 'chat')
    await user.clear(within(dialog).getByTestId('sync-model-name-0'))
    await user.type(within(dialog).getByTestId('sync-model-name-0'), 'public-gpt-4o')
    await user.click(within(dialog).getByTestId('sync-model-1'))
    await user.click(within(dialog).getByRole('button', { name: 'Write route drafts' }))
    await within(dialog).findByTestId('model-sync-done')
    expect(onSyncModels).toHaveBeenCalledWith([
      {
        namespace: 'default', entryId: 'chat', routeKey: 'public-gpt-4o',
        spec: {
          model: 'public-gpt-4o', operationId: 'openai.chat',
          targets: [{ pool: 'openai', weight: 100 }], l1Pipeline: {},
        },
      },
    ])
  })

  it('reports control-plane network unreachable and never offers sync for self-hosted pools', async () => {
    const user = userEvent.setup()
    renderWorkspace({
      probe: async () => ({
        ok: false, probeOrigin: 'control-plane', statusCode: 0, latencyMs: 98,
        errorCode: 'control_plane_network_unreachable', models: [], modelCount: 0,
      }),
    })
    await user.click(screen.getByTestId('probe-pool-vllm'))
    expect(await screen.findByTestId('pool-probe-inline-vllm')).toHaveTextContent('Control-plane network unreachable')
    expect(screen.getByTestId('sync-pool-vllm')).toBeDisabled()
    expect(screen.getByTestId('pool-row-actions-vllm')).toHaveTextContent('Self-hosted: no Sync Models.')
  })

  it('writes route drafts through PUT with If-Match on existing revisions only', async () => {
    const user = userEvent.setup()
    const state = createDefaultFixtureState()
    const fixture = createAdminFixtureFetch(state)
    const writes: { path: string; ifMatch: string; body: unknown }[] = []
    const client = new AdminClient({
      getToken: () => 'test-token',
      fetchImpl: async (input, init) => {
        if (init?.method === 'PUT') {
          writes.push({
            path: String(input),
            ifMatch: new Headers(init.headers).get('If-Match') ?? '',
            body: JSON.parse(String(init.body ?? '{}')),
          })
        }
        return fixture(input, init)
      },
    })
    render(
      <ResourceWorkspace
        view="pool"
        resources={resources}
        status={{}}
        refreshing={false}
        onRefresh={() => {}}
        onCreate={async () => {}}
        onSelect={() => {}}
        onDeleteRequest={() => {}}
        onOpenView={() => {}}
        loading={false}
        client={client}
        onProbeUpstream={async () => ({
          ok: true, probeOrigin: 'control-plane', statusCode: 200, latencyMs: 9,
          models: ['demo-model', 'gpt-4o'], modelCount: 2,
        })}
      />,
    )
    await user.click(screen.getByTestId('probe-pool-openai'))
    await screen.findByTestId('pool-probe-inline-openai')
    await user.click(screen.getByTestId('sync-pool-openai'))
    const dialog = await screen.findByTestId('model-sync-dialog')
    await user.selectOptions(within(dialog).getByTestId('field-sync-entry'), 'chat')
    await user.click(within(dialog).getByRole('button', { name: 'Write route drafts' }))
    await within(dialog).findByTestId('model-sync-done')
    expect(writes.map((item) => item.path)).toEqual([
      '/admin/v1/namespaces/default/entries/chat/routes/demo-model',
      '/admin/v1/namespaces/default/entries/chat/routes/gpt-4o',
    ])
    expect(writes.map((item) => item.ifMatch)).toEqual(['rev-route-1', ''])
    expect(writes[0].body).toMatchObject({ targets: [{ pool: 'openai', weight: 100 }] })
    expect(state.routes['default/demo-model'].spec.targets).toEqual([{ pool: 'openai', weight: 100 }])
  })

  it('hides inline probe/sync actions when no probe callback or client is supplied', () => {
    render(
      <ResourceWorkspace
        view="pool"
        resources={resources}
        status={{}}
        refreshing={false}
        onRefresh={() => {}}
        onCreate={async () => {}}
        onSelect={() => {}}
        onDeleteRequest={() => {}}
        onOpenView={() => {}}
        loading={false}
      />,
    )
    expect(screen.queryByTestId('pool-row-actions-openai')).not.toBeInTheDocument()
    expect(screen.queryByTestId('probe-pool-openai')).not.toBeInTheDocument()
  })
})
