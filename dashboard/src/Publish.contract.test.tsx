import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import App from './App'
import type { ReleaseRequest } from './api/types'

const meta = (namespace: string, name: string) => ({
  namespace, name, revision: `rev-${name}`, source: { kind: 'admin' },
})
const resources = {
  entries: [
    { meta: meta('default', 'chat'), spec: { releaseGroup: 'blue', protocol: { active: 'protocol@v2' } } },
    { meta: meta('other', 'chat'), spec: { releaseGroup: 'green', protocol: { active: 'protocol@v2' } } },
  ],
  routes: [
    {
      meta: meta('default', 'public'),
      entryId: 'chat',
      spec: {
        targets: [{ pool: 'default/backend', weight: 100 }],
        l1Pipeline: {
          filter: [{ active: 'route-filter@v1' }],
          score: [{ active: 'unused-stage@v1' }],
        },
      },
    },
    {
      meta: meta('other', 'public'),
      entryId: 'chat',
      spec: { targets: [{ pool: 'other/backend', weight: 100 }] },
    },
  ],
  pools: [
    { meta: meta('default', 'backend'), spec: { credentialRef: 'default/api-key' } },
    { meta: meta('other', 'backend'), spec: { credentialRef: 'other/api-key' } },
    { meta: meta('default', 'unused'), spec: { credentialRef: 'unused' } },
  ],
  credentials: [
    { meta: meta('default', 'api-key') },
    { meta: meta('other', 'api-key') },
    { meta: meta('default', 'unused') },
  ],
  plugins: [
    { meta: meta('default', 'protocol'), spec: { version: 'v2' } },
    { meta: meta('other', 'protocol'), spec: { version: 'v2' } },
    { meta: meta('default', 'protocol'), spec: { version: 'v3' } },
    { meta: meta('default', 'route-filter'), spec: { version: 'v1' } },
    { meta: meta('default', 'unused-stage'), spec: { version: 'v1' } },
  ],
}

const blue = { releaseGroup: 'blue', desiredRevision: '', converged: false }
const green = { releaseGroup: 'green', desiredRevision: 'actual-green-base', converged: true }

function setup(readStatus: () => unknown, publishStatuses: number[] = [], snapshot = resources) {
  const requests: ReleaseRequest[] = []
  const fetchImpl: typeof fetch = async (input, init) => {
    const url = new URL(String(input), 'http://dashboard.local')
    if (url.pathname === '/admin/v1/status') return Response.json(readStatus())
    if (url.pathname === '/admin/v1/snapshot') {
      return Response.json({ version: 'dev', redacted: false, resources: snapshot })
    }
    if (url.pathname.startsWith('/admin/v1/releases') && init?.method === 'POST') {
      const request = JSON.parse(String(init.body)) as ReleaseRequest
      requests.push(request)
      if (url.pathname.endsWith('/preview')) {
        return Response.json({
          plan: { revision: 'candidate' }, issues: null,
          diff: { baseRevision: request.baseRevision, candidateRevision: 'candidate', selected: request.selections },
        })
      }
      const status = publishStatuses.shift() ?? 202
      if (status !== 202) return Response.json({ code: 'unavailable', message: 'Please retry', status }, { status })
      return Response.json({
        ...request, id: request.requestId, candidateRevision: 'candidate', planDigest: 'digest', state: 'Warming',
      }, { status })
    }
    return new Response(null, { status: 404 })
  }
  render(<App useFixture={false} fetchImpl={fetchImpl} />)
  return requests
}

async function openPublish() {
  const user = userEvent.setup()
  await user.type(screen.getByTestId('token-input'), 'fake-token')
  await user.click(screen.getByRole('button', { name: /sign in/i }))
  await user.click(await screen.findByTestId('tab-publish'))
  return user
}

describe('Dashboard release requests against Admin response shapes', () => {
  it('uses the selected group and sends only its routes and referenced declarations to preview and publish', async () => {
    const requests = setup(() => ({ releaseGroups: [blue, green] }))
    const user = await openPublish()
    await user.selectOptions(screen.getByLabelText('Release group'), 'blue')
    expect(screen.getByLabelText('Base revision')).toHaveValue('')
    await user.click(screen.getByRole('button', { name: 'Preview' }))
    await screen.findByRole('heading', { name: 'Preview diff' })
    expect(screen.getByText('default/public')).toBeInTheDocument()
    await user.click(screen.getByTestId('publish-button'))
    await screen.findByTestId('publish-message')
    const selections = [
      { namespace: 'default', kind: 'entry', name: 'chat', revision: 'rev-chat' },
      { namespace: 'default', kind: 'route', name: 'public', revision: 'rev-public' },
      { namespace: 'default', kind: 'pool', name: 'backend', revision: 'rev-backend' },
      { namespace: 'default', kind: 'credential', name: 'api-key', revision: 'rev-api-key' },
      { namespace: 'default', kind: 'plugin', name: 'protocol@v2', revision: 'rev-protocol' },
      { namespace: 'default', kind: 'plugin', name: 'route-filter@v1', revision: 'rev-route-filter' },
    ]
    expect(requests[0]).toMatchObject({
      releaseGroup: 'blue', baseRevision: '', selections: expect.arrayContaining(selections),
    })
    expect(requests[0].selections).toHaveLength(selections.length)
    expect(requests[1]).toEqual({ ...requests[0], requestId: expect.any(String) })
    expect(requests[1].requestId).not.toBe('req-dashboard-1')
  })

  it('loads the selected group base and preserves an explicitly supplied base and request ID', async () => {
    let desiredRevision = green.desiredRevision
    const requests = setup(() => ({
      releaseGroups: [blue, { ...green, desiredRevision }],
    }))
    const user = await openPublish()
    await user.selectOptions(screen.getByLabelText('Release group'), 'green')
    expect(screen.getByLabelText('Base revision')).toHaveValue('actual-green-base')
    fireEvent.change(screen.getByLabelText('Base revision'), { target: { value: 'explicit-base' } })
    fireEvent.change(screen.getByLabelText('Request ID'), { target: { value: 'explicit-id' } })
    desiredRevision = 'new-base'
    await user.click(screen.getByTestId('publish-button'))
    await screen.findByTestId('publish-message')
    expect(requests).toEqual([expect.objectContaining({
      releaseGroup: 'green', baseRevision: 'explicit-base', requestId: 'explicit-id',
    })])
    expect(screen.getByLabelText('Request ID')).toHaveValue('explicit-id')
    expect(screen.getByLabelText('Base revision')).toHaveValue('explicit-base')
    await user.click(screen.getByRole('button', { name: 'Use current revision' }))
    expect(screen.getByLabelText('Base revision')).toHaveValue('new-base')
  })

  it('reuses the generated request ID and base on retry before generating a new ID', async () => {
    const requests = setup(() => ({ releaseGroups: [green] }), [503, 202])
    const user = await openPublish()
    const id = (screen.getByLabelText('Request ID') as HTMLInputElement).value
    await user.click(screen.getByTestId('publish-button'))
    expect(await screen.findByTestId('publish-message')).toHaveTextContent('Please retry')
    expect(screen.getByLabelText('Request ID')).toHaveValue(id)
    await user.click(screen.getByTestId('publish-button'))
    expect(await screen.findByTestId('publish-message')).toHaveTextContent(/publish accepted/i)
    expect(requests[1]).toEqual(requests[0])
    expect(requests[1].requestId).toBe(id)
    expect(screen.getByLabelText('Request ID')).not.toHaveValue(id)
  })

  it('keeps the legacy split status group and committed revision usable', async () => {
    const requests = setup(() => ({ releaseGroup: 'green', committedRevision: 'legacy-base', converged: true }))
    const user = await openPublish()
    expect(screen.getByLabelText('Release group')).toHaveValue('green')
    expect(screen.getByLabelText('Base revision')).toHaveValue('legacy-base')
    await user.click(screen.getByRole('button', { name: 'Preview' }))
    await waitFor(() => expect(requests[0]).toMatchObject({ releaseGroup: 'green', baseRevision: 'legacy-base' }))
  })

  it('does not publish against an old status with no reliable release group', async () => {
    const requests = setup(() => ({ ready: true, committedRevision: 'unscoped-base' }))
    await openPublish()
    expect(screen.getByText(/no release groups reported/i)).toBeInTheDocument()
    expect(screen.getByTestId('publish-button')).toBeDisabled()
    expect(requests).toHaveLength(0)
  })

  it('does not use declarations from a different group to build an empty or unrelated release', async () => {
    const requests = setup(() => ({ releaseGroups: [{ ...blue, releaseGroup: 'absent' }] }))
    const user = await openPublish()
    await user.click(screen.getByTestId('publish-button'))
    expect(await screen.findByTestId('publish-message')).toHaveTextContent(/no entries/i)
    expect(requests).toHaveLength(0)
  })

  it('keeps namespace and entry name separate when matching routes to a composite entry name', async () => {
    const snapshot = {
      ...resources,
      entries: [
        { ...resources.entries[0], meta: meta('default', 'chat/shard') },
        { ...resources.entries[1], meta: meta('default/chat', 'shard') },
      ],
      routes: [
        { ...resources.routes[0], entryId: 'chat/shard' },
        { ...resources.routes[1], meta: meta('default/chat', 'foreign'), entryId: 'shard' },
      ],
    }
    const requests = setup(() => ({ releaseGroups: [blue] }), [], snapshot)
    const user = await openPublish()
    await user.click(screen.getByRole('button', { name: 'Preview' }))
    await screen.findByRole('heading', { name: 'Preview diff' })
    expect(requests[0].selections.filter(({ kind }) => kind === 'entry' || kind === 'route')).toEqual([
      { namespace: 'default', kind: 'entry', name: 'chat/shard', revision: 'rev-chat/shard' },
      { namespace: 'default', kind: 'route', name: 'public', revision: 'rev-public' },
    ])
  })
})
