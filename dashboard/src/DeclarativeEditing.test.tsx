import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { BackendPool, BuiltinPluginInfo, Entry, ListedResource, ModelRoute } from './api/types'
import { DeleteConfirm } from './components/DeleteConfirm'
import { EntryForm } from './components/EntryForm'
import { PoolForm } from './components/PoolForm'
import { ResourceWorkspace } from './components/ResourceWorkspace'
import { RouteForm } from './components/RouteForm'

const meta = (name: string, source: 'api' | 'crd' = 'api') => ({
  namespace: 'default', name, revision: 'rev-1', source: { kind: source },
})

const entry: Entry = {
  meta: meta('chat'),
  authMode: 'public',
  spec: {
    releaseGroup: 'default', listener: 'data', host: '*', pathPrefix: '/', matchMode: 'by_model',
    protocol: { active: 'openai-chat@builtin' },
    primaryAuth: { active: 'api-key@builtin', config: { useGlobalKeys: true } },
  },
}

const pool: BackendPool = {
  meta: meta('vllm'),
  spec: {
    kind: 'self_hosted', protocol: { active: 'openai-chat@builtin' }, upstreamModel: 'Qwen/Qwen3-8B',
    staticEndpoints: [{ id: 'ep-1', generation: '1', address: 'http://127.0.0.1:8000', selectable: true }],
    l2Pipeline: {},
  },
}

const route: ModelRoute = {
  meta: meta('demo-model'),
  entryId: 'chat',
  spec: { model: 'demo-model', operationId: 'openai.chat', targets: [{ pool: 'vllm', weight: 100 }], l1Pipeline: {} },
}

const catalog: BuiltinPluginInfo[] = [
  { name: 'api-key', version: 'builtin', category: 'auth', runtime: 'builtin', key: 'api-key@builtin', stages: ['Authenticate'], publishable: true, state: 'executable' },
  { name: 'access-log', version: 'builtin', category: 'observer', runtime: 'builtin', key: 'access-log@builtin', stages: ['ConsumeEvents'], publishable: true, state: 'executable' },
  { name: 'telemetry', version: 'builtin', category: 'observer', runtime: 'builtin', key: 'telemetry@builtin', stages: ['ConsumeEvents'], publishable: false, state: 'registered' },
  { name: 'healthy', version: 'builtin', category: 'l2', runtime: 'builtin', key: 'healthy@builtin', stages: ['Filter'], publishable: true, state: 'executable' },
  { name: 'vllm', version: 'builtin', category: 'metrics_collector', runtime: 'builtin', key: 'vllm@builtin', stages: ['CollectSignals'], publishable: true, state: 'executable' },
  { name: 'session-sticky', version: 'builtin', category: 'l2', runtime: 'builtin', key: 'session-sticky@builtin', stages: ['Score'], publishable: false, state: 'registered' },
]

function listed(kind: ListedResource['kind'], name: string, summary = ''): ListedResource {
  return { kind, meta: meta(name), summary }
}

describe('declarative editing safety', () => {
  it('disables anonymous authentication for a public entry and lists child routes', () => {
    const onSave = vi.fn(async (spec: typeof entry.spec) => ({ ...entry, spec }))
    render(
      <EntryForm
        entry={entry}
        builtinPlugins={catalog}
        routes={[{ namespace: 'default', name: 'demo-model', entryId: 'chat', model: 'demo-model', revision: 'rev-1' }]}
        onSave={onSave}
      />,
    )
    expect(screen.getByTestId('public-anonymous-disabled')).toBeInTheDocument()
    expect((screen.getByTestId('field-caller-auth') as HTMLSelectElement).querySelector('option[value="anonymous"]')).toBeDisabled()
    expect(screen.getByTestId('entry-route-count')).toHaveTextContent('1')
    expect(screen.getByTestId('entry-routes')).toHaveTextContent('demo-model')
    expect(screen.getByTestId('observer-access-log@builtin')).toBeInTheDocument()
    expect(screen.queryByTestId('observer-telemetry@builtin')).not.toBeInTheDocument()
  })

  it('forces an owning-entry dropdown, structured weights and CRD read-only protection on routes', () => {
    render(<RouteForm route={{ ...route, meta: meta('demo-model', 'crd') }} entries={['chat']} pools={['vllm']} builtinPlugins={catalog} onSave={async () => route} />)
    expect(screen.getByTestId('field-route-entry')).toHaveValue('chat')
    expect(screen.getByTestId('field-route-entry')).toBeDisabled()
    expect(screen.getByTestId('route-weight-hint')).toHaveTextContent(/failover backup/)
    expect(screen.getByTestId('route-l1-mounts')).toBeInTheDocument()
    expect(screen.getByTestId('crd-readonly-warning')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Save draft' })).toBeDisabled()
  })

  it('offers dynamic L2 and metrics mounts, replica editing and CRD protection on pools', async () => {
    const user = userEvent.setup()
    render(<PoolForm pool={pool} builtinPlugins={catalog} onSave={async () => pool} />)
    expect(screen.getByTestId('l2-filter-healthy@builtin')).toBeInTheDocument()
    expect(screen.queryByTestId('l2-score-session-sticky@builtin')).not.toBeInTheDocument()
    expect(screen.getByTestId('mount-vllm@builtin')).toBeInTheDocument()
    expect(screen.getByTestId('self-hosted-hint')).toHaveTextContent(/Sync Models is not available/)
    await user.click(screen.getByTestId('add-pool-endpoint'))
    expect(screen.getByTestId('pool-endpoint-row-1')).toBeInTheDocument()
    expect(screen.getByTestId('field-pool-endpoint-id-0')).toHaveValue('ep-1')

    const { unmount } = render(<PoolForm pool={{ ...pool, meta: meta('vllm', 'crd') }} onSave={async () => pool} />)
    expect(screen.getAllByTestId('crd-readonly-warning').length).toBeGreaterThan(0)
    unmount()
  })

  it('lists dependency references in delete confirmation and surfaces backend feedback', () => {
    render(
      <DeleteConfirm
        open
        resourceName="default/vllm"
        references={[{ label: 'route default/demo-model', field: 'spec.targets[].pool' }]}
        error="Admin rejected: dependency_unsatisfied"
        onCancel={() => {}}
        onConfirm={() => {}}
      />,
    )
    expect(screen.getByTestId('delete-references')).toHaveTextContent('route default/demo-model')
    expect(screen.getByTestId('delete-backend-feedback')).toHaveTextContent('dependency_unsatisfied')
  })
})

describe('entries and model routes association', () => {
  const resources = [listed('entry', 'chat', ''), listed('route', 'demo-model', 'entry=chat')]

  function workspace(view: 'entry' | 'route', onOpenView = vi.fn()) {
    return {
      onOpenView,
      element: (
        <ResourceWorkspace
          view={view}
          resources={resources}
          routes={[route]}
          status={{}}
          refreshing={false}
          onRefresh={() => {}}
          onCreate={async () => {}}
          onSelect={() => {}}
          onDeleteRequest={() => {}}
          onOpenView={onOpenView}
          loading={false}
        />
      ),
    }
  }

  it('shows a route count badge and can jump to a filtered route list', async () => {
    const user = userEvent.setup()
    const onOpenView = vi.fn()
    const { element } = workspace('entry', onOpenView)
    const { rerender } = render(element)
    expect(screen.getByTestId('entry-routes-badge-chat')).toHaveTextContent('1 route')
    await user.click(screen.getByTestId('entry-routes-badge-chat'))
    expect(onOpenView).toHaveBeenCalledWith('route')
    const next = workspace('route', onOpenView)
    rerender(next.element)
    expect(screen.getByTestId('route-entry-filter')).toHaveValue('chat')
    expect(screen.getByTestId('resource-row-route-demo-model')).toBeInTheDocument()
  })

  it('opens a route create dialog prefilled with the owning entry', async () => {
    const user = userEvent.setup()
    const { element } = workspace('entry')
    render(element)
    await user.click(screen.getByTestId('entry-add-route-chat'))
    const dialog = await screen.findByRole('dialog', { name: 'New resource' })
    expect(within(dialog).getByLabelText('Resource type')).toHaveValue('route')
    expect(within(dialog).getByLabelText('Entry name')).toHaveValue('chat')
  })
})
