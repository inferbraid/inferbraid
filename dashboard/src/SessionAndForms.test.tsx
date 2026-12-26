import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import App from './App'
import { createAdminFixtureFetch, createDefaultFixtureState } from './api/fixture'
import type { BackendPool, BackendPoolSpec, Credential, Entry, EntrySpec, ModelRoute, ModelRouteSpec } from './api/types'
import { CredentialForm } from './components/CredentialForm'
import { EntryForm } from './components/EntryForm'
import { PoolForm } from './components/PoolForm'
import { RouteForm } from './components/RouteForm'
import { formatHashRoute, parseHashRoute } from './lib/hashRoute'

describe('hash route parsing', () => {
  it('round-trips views and resource deep links', () => {
    expect(parseHashRoute('')).toEqual({ view: 'overview' })
    expect(parseHashRoute('#/pool/default/aigw-pool')).toEqual({
      view: 'pool',
      namespace: 'default',
      name: 'aigw-pool',
    })
    expect(formatHashRoute({ view: 'pool', namespace: 'default', name: 'aigw-pool' }))
      .toBe('#/pool/default/aigw-pool')
    expect(parseHashRoute('#/unknown')).toEqual({ view: 'overview' })
  })
})

describe('session persistence across reload', () => {
  it('restores workspace and hash route when /admin/v1/session is authenticated', async () => {
    window.history.replaceState(null, '', '#/pool/default/gpu-pool')
    const state = createDefaultFixtureState()
    const baseFetch = createAdminFixtureFetch(state)
    const sessionFetch: typeof fetch = async (input, init) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
      if (url.endsWith('/admin/v1/session')) {
        return new Response(JSON.stringify({ authenticated: true }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      }
      // Inject bearer header on server-side simulation as the cookie middleware does.
      const headers = new Headers(init?.headers)
      if (!headers.has('Authorization')) headers.set('Authorization', 'Bearer test-token')
      return baseFetch(input, { ...init, headers })
    }

    render(<App useFixture={false} fetchImpl={sessionFetch} />)
    expect(await screen.findByTestId('pool-form')).toBeInTheDocument()
    expect(screen.getByTestId('resource-row-pool-gpu-pool')).toBeInTheDocument()
    expect(localStorage.length).toBe(0)
    expect(sessionStorage.length).toBe(0)
  })
})

describe('form bug fixes', () => {
  it('hydrates top-level Entry.callerKeys and preserves existing key id when adding a second key', async () => {
    const user = userEvent.setup()
    let savedSpec: EntrySpec | undefined
    const entry: Entry = {
      meta: { namespace: 'default', name: 'chat', revision: 'rev-1', source: { kind: 'admin' } },
      authMode: 'public',
      callerKeys: [{ id: 'key-existing', subject: 'local-user' }],
      spec: {
        releaseGroup: 'local',
        listener: 'data',
        host: '*',
        pathPrefix: '/',
        matchMode: 'by_model',
        protocol: { active: 'openai-chat@builtin' },
        primaryAuth: { active: 'api-key@builtin', config: {} },
      },
    }
    render(
      <EntryForm
        entry={entry}
        onSave={async (spec) => {
          savedSpec = spec
          return { ...entry, meta: { ...entry.meta, revision: 'rev-2' }, spec }
        }}
      />,
    )
    expect(screen.getByDisplayValue('local-user')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Add caller key' }))
    await user.type(screen.getByLabelText('Caller key 2'), 'second-secret')
    await user.type(screen.getByLabelText('Caller identity 2'), 'bob')
    await user.click(screen.getByRole('button', { name: 'Save draft' }))
    await waitFor(() => expect(savedSpec).toBeDefined())
    const config = savedSpec?.primaryAuth?.config as { callerKeys?: Array<{ id?: string; subject: string; secret?: string }> }
    expect(config.callerKeys).toEqual([
      { id: 'key-existing', subject: 'local-user' },
      { subject: 'bob', secret: 'second-secret' },
    ])
  })

  it('clears l2Pipeline when switching a pool from self_hosted to external', async () => {
    const user = userEvent.setup()
    let savedSpec: BackendPoolSpec | undefined
    const pool: BackendPool = {
      meta: { namespace: 'default', name: 'p1', revision: 'rev-1', source: { kind: 'admin' } },
      spec: {
        kind: 'self_hosted',
        protocol: { active: 'openai-chat@builtin' },
        upstreamAuth: 'none',
        staticEndpoints: [{ id: 'ep-1', generation: '1', address: 'https://models.example.test', selectable: true }],
        l2Pipeline: {
          filter: [{ active: 'healthy@builtin' }],
          score: [{ active: 'least-request@builtin' }],
          pick: [{ active: 'pick@builtin' }],
        },
      },
    }
    render(
      <PoolForm
        pool={pool}
        onSave={async (spec) => {
          savedSpec = spec
          return { ...pool, meta: { ...pool.meta, revision: 'rev-2' }, spec }
        }}
      />,
    )
    await user.selectOptions(screen.getByTestId('field-pool-kind'), 'external')
    await user.click(screen.getByRole('button', { name: 'Save draft' }))
    await waitFor(() => expect(savedSpec).toBeDefined())
    expect(savedSpec?.kind).toBe('external')
    expect(savedSpec?.l2Pipeline).toEqual({})
  })

  it('allows rotating a credential again after a successful write', async () => {
    const user = userEvent.setup()
    const writes: string[] = []
    const existing: Credential = {
      meta: { namespace: 'default', name: 'upstream', revision: 'rev-1', source: { kind: 'admin' } },
      versions: [{ version: 'v1', status: 'active' }],
    }
    render(
      <CredentialForm
        existing={existing}
        onSubmit={async (write) => { writes.push(write.material) }}
      />,
    )
    const input = screen.getByTestId('credential-material')
    await user.type(input, 'Bearer first-token')
    await user.click(screen.getByRole('button', { name: 'Write credential version' }))
    expect(await screen.findByTestId('credential-cleared')).toBeInTheDocument()
    expect(input).toHaveValue('')
    expect(input).not.toBeDisabled()
    await user.type(input, 'Bearer second-token')
    await user.click(screen.getByRole('button', { name: 'Write credential version' }))
    await waitFor(() => expect(writes).toEqual(['Bearer first-token', 'Bearer second-token']))
  })

  it('warns when failover is selected with fewer than two pools', async () => {
    const user = userEvent.setup()
    const route: ModelRoute = {
      meta: { namespace: 'default', name: 'r1', revision: 'rev-1', source: { kind: 'admin' } },
      entryId: 'chat',
      spec: {
        model: 'Qwen3.5-9B',
        operationId: 'openai.chat',
        targets: [{ pool: 'aigw-pool', weight: 100 }],
        l1Pipeline: {},
      },
    }
    render(<RouteForm route={route} pools={['aigw-pool', 'backup-pool']} onSave={async () => route} />)
    await user.selectOptions(screen.getByTestId('field-route-l1-preset'), 'weights-failover')
    expect(screen.getByTestId('failover-pool-hint')).toBeInTheDocument()
  })

  it('opens resource editing in a modal dialog instead of a side pane and resets hash on close', async () => {
    const user = userEvent.setup()
    render(<App useFixture />)
    const tokenInput = screen.getByTestId('token-input')
    await user.clear(tokenInput)
    await user.type(tokenInput, 'test-token')
    await user.click(screen.getByRole('button', { name: /sign in/i }))
    await user.click(await screen.findByTestId('type-tab-pool'))
    expect(screen.queryByTestId('edit-resource-dialog')).not.toBeInTheDocument()

    await user.click(await screen.findByTestId('resource-row-pool-gpu-pool'))
    const dialog = await screen.findByTestId('edit-resource-dialog')
    expect(dialog.tagName).toBe('DIALOG')
    expect(await screen.findByTestId('field-pool-kind')).toBeInTheDocument()
    expect(window.location.hash).toBe('#/pool/default/gpu-pool')

    await user.click(screen.getByTestId('close-editor'))
    expect(screen.queryByTestId('edit-resource-dialog')).not.toBeInTheDocument()
    expect(window.location.hash).toBe('#/pool')
  })

  it('creates, reveals once, toggles, and deletes namespace Caller API keys without publishing', async () => {
    const user = userEvent.setup()
    render(<App useFixture />)
    const tokenInput = screen.getByTestId('token-input')
    await user.clear(tokenInput)
    await user.type(tokenInput, 'test-token')
    await user.click(screen.getByRole('button', { name: /sign in/i }))

    await user.click(await screen.findByTestId('tab-caller-keys'))
    await user.click(await screen.findByTestId('new-caller-key'))
    await user.type(screen.getByTestId('field-ck-name'), 'team-shared')
    await user.type(screen.getByTestId('field-ck-models'), 'demo-model')
    await user.type(screen.getByTestId('field-ck-expires'), '2099-01-01T00:00:00Z')
    await user.click(screen.getByTestId('save-caller-key'))

    const revealed = await screen.findByTestId('revealed-caller-key-value')
    expect(revealed.textContent).toMatch(/^ib-key-/)
    await user.click(screen.getByTestId('close-caller-key-dialog'))

    const row = await screen.findByTestId('caller-key-row-team-shared')
    expect(row).toHaveTextContent('subject team-shared')
    expect(row).toHaveTextContent('demo-model')
    expect(row).toHaveTextContent('2099-01-01T00:00:00Z')
    expect(screen.getByTestId('caller-key-status-team-shared')).toHaveTextContent('Active')

    await user.click(screen.getByTestId('edit-caller-key-team-shared'))
    await user.clear(screen.getByTestId('field-ck-models'))
    await user.clear(screen.getByTestId('field-ck-expires'))
    await user.click(screen.getByTestId('save-caller-key'))
    await waitFor(() => expect(row).toHaveTextContent('All models'))
    expect(row).not.toHaveTextContent('2099-01-01T00:00:00Z')
    await user.click(screen.getByTestId('close-caller-key-dialog'))

    await user.click(screen.getByTestId('toggle-caller-key-team-shared'))
    await waitFor(() => expect(screen.getByTestId('caller-key-status-team-shared')).toHaveTextContent('Disabled'))

    await user.click(screen.getByTestId('delete-caller-key-team-shared'))
    await user.click(await screen.findByTestId('confirm-delete'))
    await waitFor(() => expect(screen.queryByTestId('caller-key-row-team-shared')).not.toBeInTheDocument())
  })

  it('displays live built-in plugins catalog on Plugin center and switches Playground tabs', async () => {
    const user = userEvent.setup()
    render(<App useFixture />)
    const tokenInput = screen.getByTestId('token-input')
    await user.clear(tokenInput)
    await user.type(tokenInput, 'test-token')
    await user.click(screen.getByRole('button', { name: /sign in/i }))

    await user.click(await screen.findByTestId('tab-plugins'))
    const center = await screen.findByTestId('plugin-center')
    expect(center).toHaveTextContent('api-key@builtin')
    expect(center).toHaveTextContent('executable')
    expect(center).toHaveTextContent('registered')

    await user.click(screen.getByTestId('tab-explain'))
    expect(screen.getByTestId('tab-explain-route')).toHaveAttribute('aria-selected', 'true')
    expect(screen.queryByTestId('try-request-form')).not.toBeInTheDocument()

    await user.click(screen.getByTestId('tab-try-chat'))
    expect(screen.getByTestId('tab-try-chat')).toHaveAttribute('aria-selected', 'true')
    expect(screen.getByTestId('try-request-form')).toBeInTheDocument()
    expect(screen.getByTestId('field-try-model')).toBeInTheDocument()
    expect(screen.getByTestId('field-try-path')).toBeInTheDocument()
  })
})

describe('preserving plugin mounts in resource forms', () => {
  const targets = [{ pool: 'primary', weight: 100 }, { pool: 'backup', weight: 0 }]
  const failoverConfig = { order: ['primary', 'backup'], maxAttempts: 2, retryOn: ['upstream_not_sent'] }
  const failover = { active: 'failover@builtin', config: failoverConfig }
  const externalL1 = {
    match: [{ active: 'route-match@v1', carrier: 'wasm', config: { aliases: ['canary'] } }],
    filter: [{
      active: 'route-filter@v2', mountId: 'filter', carrier: 'grpc',
      timeoutMillis: 100, failurePolicy: 'fail_closed', config: { region: { allowed: ['west'] } },
    }],
  }

  function renderRoute(l1Pipeline: ModelRouteSpec['l1Pipeline']) {
    const route: ModelRoute = {
      meta: { namespace: 'default', name: 'chat-route', revision: 'rev-1', source: { kind: 'admin' } },
      entryId: 'chat',
      spec: { model: 'original', operationId: 'openai.chat', targets, l1Pipeline },
    }
    const writes: ModelRouteSpec[] = []
    render(<RouteForm route={route} onSave={async (spec) => {
      writes.push(spec)
      return { ...route, spec }
    }} />)
    return writes
  }

  it.each([
    ['external Match and Filter', externalL1],
    ['ordered custom stages and Select', {
      ...externalL1,
      filter: [...externalL1.filter, { active: 'another@v2', config: [false, 0, null] }],
      select: [{ active: 'picker@v2', mountId: 'one', config: { nested: ['b', 'a'] } }],
      future: [{ active: 'future@v1' }],
    } as ModelRouteSpec['l1Pipeline']],
    ['external stages alongside builtin Failover', { ...externalL1, failover: [failover] }],
    ['custom builtin Failover order', { failover: [{ ...failover, config: { ...failoverConfig, order: ['backup', 'primary'] } }] }],
    ['custom builtin Failover config', { failover: [{ ...failover, config: { ...failoverConfig, retryOn: ['custom_failure'] } }] }],
    ['builtin Failover mount options', { failover: [{ ...failover, mountId: 'fallback', timeoutMillis: 75 }] }],
  ] satisfies [string, NonNullable<ModelRouteSpec['l1Pipeline']>][])('preserves %s when editing the route model', async (_label, l1Pipeline) => {
    const user = userEvent.setup()
    const writes = renderRoute(l1Pipeline)
    const model = screen.getByLabelText('Model name')
    await user.clear(model)
    await user.type(model, 'updated')
    await user.click(screen.getByRole('button', { name: 'Save draft' }))
    await screen.findByText(/draft saved/i)
    expect(writes).toEqual([expect.objectContaining({ model: 'updated', l1Pipeline })])
    expect(screen.getByTestId('field-route-l1-preset')).toHaveValue('custom')
    expect(screen.getByTestId('field-route-l1-preset')).toBeDisabled()
  })

  it('rejects multiple explicit Select mounts even on direct submit', () => {
    const writes = renderRoute({ select: [{ active: 'a@v1' }, { active: 'b@v1' }] })
    expect(screen.getByRole('button', { name: 'Save draft' })).toBeDisabled()
    fireEvent.submit(screen.getByTestId('route-form'))
    expect(writes).toEqual([])
  })

  it('keeps editable presets for routes without custom mounts', async () => {
    const user = userEvent.setup()
    const writes = renderRoute({})
    await user.selectOptions(screen.getByTestId('field-route-l1-preset'), 'weights-failover')
    await user.click(screen.getByRole('button', { name: 'Save draft' }))
    await screen.findByText(/draft saved/i)
    expect(writes[0].l1Pipeline).toEqual({ failover: [failover] })
    expect(screen.getByTestId('field-route-l1-preset')).toHaveValue('weights-failover')
    fireEvent.change(screen.getByTestId('field-route-failover-attempts'), { target: { value: '3' } })
    await user.click(screen.getByRole('button', { name: 'Save draft' }))
    await screen.findByText(/draft saved/i)
    expect(writes[1].l1Pipeline).toEqual({
      failover: [{ ...failover, config: { ...failoverConfig, maxAttempts: 3 } }],
    })
  })

  it('preserves external L2 Filter and Score when editing the upstream model', async () => {
    const user = userEvent.setup()
    const l2Pipeline = {
      filter: [{ active: 'endpoint-filter@v2', carrier: 'wasm', config: { minimum: 0 } }],
      score: [
        { active: 'least-request@builtin' },
        { active: 'endpoint-score@v1', carrier: 'grpc', config: { weights: { speed: 0.8, cost: 0.2 } } },
      ],
      pick: [{ active: 'pick@builtin' }],
    }
    const pool: BackendPool = {
      meta: { namespace: 'default', name: 'primary', revision: 'rev-1', source: { kind: 'admin' } },
      spec: {
        kind: 'self_hosted',
        protocol: { active: 'openai-chat@builtin' },
        upstreamAuth: 'none',
        staticEndpoints: [{ id: 'ep-1', generation: '1', address: 'https://models.example.test', selectable: true }],
        l2Pipeline,
      },
    }
    const writes: BackendPoolSpec[] = []
    render(<PoolForm pool={pool} onSave={async (spec) => {
      writes.push(spec)
      return { ...pool, spec }
    }} />)
    expect(screen.getByTestId('field-pool-l2-preset')).toHaveValue('custom')
    await user.type(screen.getByLabelText('Upstream model'), 'updated')
    await user.click(screen.getByRole('button', { name: 'Save draft' }))
    await screen.findByText(/draft saved/i)
    expect(writes).toEqual([expect.objectContaining({ upstreamModel: 'updated', l2Pipeline })])
  })
})

describe('catalog availability', () => {
  it.each([
    [403, 'Access denied'],
    [404, 'Support unknown'],
    [503, 'Query unavailable'],
    [200, 'The catalog is empty'],
  ] as const)('keeps the route read-only with catalog status %s and still queries telemetry', async (status, message) => {
    const fixture = createAdminFixtureFetch(createDefaultFixtureState())
    const user = userEvent.setup()
    const writes: string[] = []
    render(<App useFixture fetchImpl={async (input, init) => {
      if (String(input).endsWith('/plugins')) {
        return Response.json(status === 200 ? { plugins: [] } : { message: 'private' }, { status })
      }
      if (init?.method === 'PUT') writes.push(String(input))
      return fixture(input, init)
    }} />)
    await user.type(screen.getByTestId('token-input'), 'test-token')
    await user.click(screen.getByRole('button', { name: /sign in/i }))
    await screen.findByTestId('telemetry-kpis')
    await user.click(screen.getByTestId('type-tab-route'))
    expect(screen.getByText(new RegExp(message))).toBeInTheDocument()
    expect(screen.queryByText('private')).toBeNull()
    await user.click(screen.getAllByTestId(/^resource-row-route-/)[0])
    const form = await screen.findByTestId('route-form')
    expect(form.querySelector('button[type=submit]')).toBeDisabled()
    fireEvent.submit(form)
    expect(writes).toEqual([])
  })
})
