import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import App from './App'
import { createAdminFixtureFetch, createDefaultFixtureState } from './api/fixture'
import type { NewResourceKind } from './lib/createResource'

async function setup(denyWrites = false) {
  const state = createDefaultFixtureState()
  const requests: { method: string; path: string; headers: Headers; body?: string }[] = []
  const fixture = createAdminFixtureFetch(state)
  render(<App useFixture fixtureState={state} fetchImpl={async (input, init) => {
    const path = String(input)
    const method = init?.method ?? 'GET'
    requests.push({ method, path, headers: new Headers(init?.headers), body: init?.body == null ? undefined : String(init.body) })
    if (denyWrites && method === 'PUT') {
      return Response.json({ code: 'forbidden', message: 'Caller is not allowed to write here', status: 403 }, { status: 403 })
    }
    return fixture(input, init)
  }} />)
  const user = userEvent.setup()
  await user.type(screen.getByLabelText('Admin bearer token'), 'test-token')
  await user.click(screen.getByRole('button', { name: 'Sign in' }))
  await screen.findByTestId('overview')
  async function create(kind: NewResourceKind, name: string) {
    await user.click(screen.getByTestId(`type-tab-${kind}`))
    await user.click(screen.getByTestId('new-resource'))
    const dialog = within(await screen.findByRole('dialog', { name: 'New resource' }))
    expect(dialog.getByLabelText('Resource type')).toHaveValue(kind)
    await user.clear(dialog.getByLabelText('Name'))
    await user.type(dialog.getByLabelText('Name'), name)
    return dialog
  }
  return { user, create, requests, state }
}

describe('Dashboard resource creation', () => {
  it('creates a credential, entry, pool and route without publishing or sending If-Match', async () => {
    const { user, create, requests, state } = await setup()
    await user.click(screen.getByTestId('type-tab-credential'))
    await user.type(screen.getByRole('searchbox'), 'unrelated filter')
    let dialog = await create('credential', 'new-key')
    await user.type(dialog.getByLabelText('Credential material'), 'clé-local')
    await user.click(dialog.getByRole('button', { name: 'Create credential' }))
    await screen.findByTestId('resource-row-credential-new-key')
    expect(screen.queryByDisplayValue('clé-local')).not.toBeInTheDocument()
    expect(localStorage.length).toBe(0)
    expect(sessionStorage.length).toBe(0)

    dialog = await create('entry', 'new-entry')
    await user.clear(dialog.getByLabelText('Host'))
    await user.type(dialog.getByLabelText('Host'), 'new.example.test')
    // Explicit trusted anonymous remains available; public API key is the default.
    await user.selectOptions(dialog.getByLabelText('Caller authentication'), 'anonymous')
    await user.click(dialog.getByRole('button', { name: 'Save draft' }))
    await screen.findByTestId('resource-row-entry-new-entry')

    dialog = await create('pool', 'new-pool')
    await user.type(dialog.getByLabelText('Endpoint URL'), 'https://models.example.test')
    await user.selectOptions(dialog.getByLabelText('Credential name'), 'new-key')
    await user.click(dialog.getByRole('button', { name: 'Save draft' }))
    await screen.findByTestId('resource-row-pool-new-pool')

    dialog = await create('route', 'new-route')
    await user.selectOptions(dialog.getByLabelText('Entry name'), 'new-entry')
    await user.selectOptions(dialog.getByLabelText('Backend pool name'), 'new-pool')
    await user.type(dialog.getByLabelText('Model name'), 'new-model')
    await user.click(dialog.getByRole('button', { name: 'Save draft' }))
    await screen.findByTestId('resource-row-route-new-route')

    const writes = requests.filter((request) => request.method !== 'GET')
    expect(writes.map(({ method, path }) => `${method} ${path}`)).toEqual([
      'PUT /admin/v1/namespaces/default/credentials/new-key',
      'PUT /admin/v1/namespaces/default/entries/new-entry',
      'PUT /admin/v1/namespaces/default/pools/new-pool',
      'PUT /admin/v1/namespaces/default/entries/new-entry/routes/new-route',
    ])
    expect(writes.every(({ headers }) => !headers.has('If-Match'))).toBe(true)
    expect(JSON.parse(writes[0].body ?? '{}')).toEqual({ material: 'Y2zDqS1sb2NhbA==' })
    expect(state.entries['default/new-entry'].spec).toMatchObject({
      listener: 'data', releaseGroup: 'default', matchMode: 'by_model', protocol: { active: 'openai-chat@builtin' },
    })
    expect(state.entries['default/new-entry'].spec.primaryAuth).toBeUndefined()
    expect(JSON.parse(writes[1].body ?? '{}').authMode).toBe('trusted')
    expect(state.pools['default/new-pool'].spec).toMatchObject({
      credentialRef: 'new-key', staticEndpoints: [{ address: 'https://models.example.test', selectable: true }],
    })
    expect(state.routes['default/new-route']).toMatchObject({
      entryId: 'new-entry', spec: { model: 'new-model', operationId: 'openai.chat', targets: [{ pool: 'new-pool', weight: 100 }] },
    })
  })

  it('defaults new entries to namespace Caller API keys and still supports inline api-key auth', async () => {
    const { user, create, state } = await setup()
    let dialog = await create('entry', 'global-entry')
    await user.clear(dialog.getByLabelText('Host'))
    await user.type(dialog.getByLabelText('Host'), 'global.example.test')
    await user.click(dialog.getByRole('button', { name: 'Save draft' }))
    await screen.findByTestId('resource-row-entry-global-entry')
    expect(state.entries['default/global-entry'].spec.primaryAuth).toEqual({
      active: 'api-key@builtin',
      config: { header: 'Authorization', useGlobalKeys: true },
    })

    dialog = await create('entry', 'keyed-entry')
    await user.clear(dialog.getByLabelText('Host'))
    await user.type(dialog.getByLabelText('Host'), 'keyed.example.test')
    await user.selectOptions(dialog.getByLabelText('Caller authentication'), 'plugin')
    await user.type(dialog.getByLabelText('Caller key'), 'caller-secret')
    await user.type(dialog.getByLabelText('Caller identity'), 'alice')
    await user.click(dialog.getByRole('button', { name: 'Save draft' }))
    await screen.findByTestId('resource-row-entry-keyed-entry')
    expect(state.entries['default/keyed-entry'].spec.primaryAuth).toEqual({
      active: 'api-key@builtin',
      config: { keys: { 'caller-secret': 'alice' } },
    })
    expect(screen.queryByDisplayValue('caller-secret')).not.toBeInTheDocument()
  })

  it('does not overwrite a same-name resource and keeps the draft after Admin rejects it', async () => {
    const { user, create, state } = await setup()
    const original = state.entries['default/chat']
    const dialog = await create('entry', 'chat')
    await user.clear(dialog.getByLabelText('Host'))
    await user.type(dialog.getByLabelText('Host'), 'changed.example.test')
    await user.selectOptions(dialog.getByLabelText('Caller authentication'), 'anonymous')
    await user.click(dialog.getByRole('button', { name: 'Save draft' }))
    expect(await dialog.findByRole('alert')).toHaveTextContent(/already exists/i)
    expect(dialog.getByLabelText('Host')).toHaveValue('changed.example.test')
    expect(state.entries['default/chat']).toEqual(original)
  })

  it('reports server authorization failures without creating a resource', async () => {
    const { user, create, requests } = await setup(true)
    const dialog = await create('pool', 'denied-pool')
    await user.type(dialog.getByLabelText('Endpoint URL'), 'https://models.example.test')
    await user.click(dialog.getByRole('button', { name: 'Save draft' }))
    expect(await dialog.findByRole('alert')).toHaveTextContent('Access denied')
    expect(dialog.getByRole('alert')).not.toHaveTextContent('Caller is not allowed to write here')
    expect(requests.filter(({ method }) => method === 'PUT')).toHaveLength(1)
    expect(screen.queryByTestId('resource-row-pool-denied-pool')).not.toBeInTheDocument()
  })

  it('rejects inline endpoint credentials and cross-namespace references without a write', async () => {
    const { user, create, requests } = await setup()
    let dialog = await create('pool', 'bad-endpoint')
    await user.type(dialog.getByLabelText('Endpoint URL'), 'https://fake-user:fake-pass@models.example.test')
    await user.click(dialog.getByRole('button', { name: 'Save draft' }))
    expect(await dialog.findByRole('alert')).toHaveTextContent(/without credentials/i)
    await user.click(dialog.getByRole('button', { name: 'Cancel' }))
    dialog = await create('route', 'bad-route')
    expect(dialog.getByRole('option', { name: 'chat' })).toBeInTheDocument()
    expect(dialog.getByRole('option', { name: 'gpu-pool' })).toBeInTheDocument()
    expect(dialog.queryByRole('option', { name: 'other/pool' })).not.toBeInTheDocument()
    expect(requests.some(({ method }) => method === 'PUT')).toBe(false)
  })

  it('does not save a scheme-only endpoint that the browser could reinterpret', async () => {
    const { user, create, requests } = await setup()
    const dialog = await create('pool', 'bad-endpoint')
    await user.type(dialog.getByLabelText('Endpoint URL'), 'https:models.example.test')
    await user.click(dialog.getByRole('button', { name: 'Save draft' }))
    expect(await dialog.findByRole('alert')).toHaveTextContent(/absolute HTTP or HTTPS/i)
    expect(requests.some(({ method }) => method === 'PUT')).toBe(false)
  })
})
