import { fixtureCapabilities } from './api/fixture'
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
          match: [{ active: 'route-match@v2' }],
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
    {
      meta: meta('default', 'backend'),
      spec: {
        kind: 'self_hosted',
        credentialRef: 'default/api-key',
        l2Pipeline: {
          filter: [{ active: 'endpoint-filter@v2' }],
          score: [{ active: 'least-request@builtin' }, { active: 'endpoint-score@v1' }],
        },
      },
    },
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
    { meta: meta('default', 'route-match'), spec: { version: 'v2' } },
    { meta: meta('default', 'route-filter'), spec: { version: 'v1' } },
    { meta: meta('default', 'endpoint-filter'), spec: { version: 'v2' } },
    { meta: meta('default', 'endpoint-score'), spec: { version: 'v1' } },
    { meta: meta('default', 'endpoint-score'), spec: { version: 'v2' } },
    { meta: meta('default', 'least-request'), spec: { version: 'builtin' } },
    { meta: meta('default', 'unused-stage'), spec: { version: 'v1' } },
  ],
}

const blue = { releaseGroup: 'blue', desiredRevision: '', converged: false }
const green = { releaseGroup: 'green', desiredRevision: 'actual-green-base', converged: true }

function setup(readStatus: () => unknown, publishStatuses: number[] = [], snapshot: unknown = resources) {
  const requests: ReleaseRequest[] = []
  const fetchImpl: typeof fetch = async (input, init) => {
    const url = new URL(String(input), 'http://dashboard.local')
    if (url.pathname === '/admin/v1/capabilities') return Response.json(fixtureCapabilities())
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

async function showAdvanced(user: Awaited<ReturnType<typeof openPublish>>) {
  const details = screen.getByText('Advanced identifiers').closest('details')
  if (!details?.open) await user.click(screen.getByText('Advanced identifiers'))
}

describe('Dashboard release requests against Admin response shapes', () => {
  const picker = { meta: meta('default', 'picker'), spec: { version: 'v2' } }
  function selectSnapshot(select: { active: string }[], plugins = [picker]) {
    return {
      ...resources,
      routes: [{ ...resources.routes[0], spec: { l1Pipeline: { select } } }],
      plugins: [...plugins, { ...picker, meta: meta('other', 'picker') }, { ...picker, spec: { version: 'v1' } }],
    }
  }

  it('previews a Select-only dependency at the exact namespace and version without enabling publish', async () => {
    const requests = setup(() => ({ releaseGroups: [blue] }), [], selectSnapshot([{ active: 'picker@v2' }]))
    const user = await openPublish()
    await user.click(screen.getByRole('button', { name: 'Preview' }))
    await screen.findByText(/Preview only\./)
    expect(requests[0].selections.filter((item) => item.kind === 'plugin')).toEqual([
      { namespace: 'default', kind: 'plugin', name: 'picker@v2', revision: 'rev-picker' },
    ])
    expect(screen.getByTestId('publish-button')).toBeDisabled()
    expect(requests).toHaveLength(1)
  })

  it.each([
    selectSnapshot([{ active: 'picker@v2' }], []),
    selectSnapshot([{ active: 'picker@v2' }], [picker, picker]),
    selectSnapshot([{ active: 'picker@v2' }, { active: 'weighted@builtin' }]),
  ])('stops before HTTP for unresolved or ambiguous Select', async (snapshot) => {
    const requests = setup(() => ({ releaseGroups: [blue] }), [], snapshot)
    const user = await openPublish()
    await user.click(screen.getByRole('button', { name: 'Preview' }))
    expect(await screen.findByTestId('publish-message')).toHaveTextContent('L1 Select')
    expect(requests).toEqual([])
  })

  it('uses the selected group and sends only its routes and referenced declarations to preview and publish', async () => {
    const requests = setup(() => ({ releaseGroups: [blue, green] }))
    const user = await openPublish()
    await user.selectOptions(screen.getByLabelText('Release group'), 'blue')
    await showAdvanced(user)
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
      { namespace: 'default', kind: 'plugin', name: 'route-match@v2', revision: 'rev-route-match' },
      { namespace: 'default', kind: 'plugin', name: 'route-filter@v1', revision: 'rev-route-filter' },
      { namespace: 'default', kind: 'plugin', name: 'endpoint-filter@v2', revision: 'rev-endpoint-filter' },
      { namespace: 'default', kind: 'plugin', name: 'endpoint-score@v1', revision: 'rev-endpoint-score' },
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
    await showAdvanced(user)
    expect(screen.getByLabelText('Base revision')).toHaveValue('actual-green-base')
    fireEvent.change(screen.getByLabelText('Base revision'), { target: { value: 'explicit-base' } })
    fireEvent.change(screen.getByLabelText('Request ID'), { target: { value: 'explicit-id' } })
    desiredRevision = 'new-base'
    await user.click(screen.getByRole('button', { name: 'Preview' }))
    await screen.findByRole('heading', { name: 'Preview diff' })
    await user.click(screen.getByTestId('publish-button'))
    await screen.findByTestId('publish-message')
    expect(requests).toEqual([
      expect.objectContaining({ releaseGroup: 'green', baseRevision: 'explicit-base' }),
      expect.objectContaining({ releaseGroup: 'green', baseRevision: 'explicit-base', requestId: 'explicit-id' }),
    ])
    expect(requests[0].selections).toEqual(requests[1].selections)
    expect(screen.getByLabelText('Request ID')).toHaveValue('explicit-id')
    expect(screen.getByLabelText('Base revision')).toHaveValue('explicit-base')
    await user.click(screen.getByRole('button', { name: 'Use current revision' }))
    expect(screen.getByLabelText('Base revision')).toHaveValue('new-base')
    expect(screen.getByTestId('publish-button')).toBeDisabled()
  })

  it('reuses the generated request ID and base on retry before generating a new ID', async () => {
    const requests = setup(() => ({ releaseGroups: [green] }), [503, 202])
    const user = await openPublish()
    await showAdvanced(user)
    const id = (screen.getByLabelText('Request ID') as HTMLInputElement).value
    await user.click(screen.getByRole('button', { name: 'Preview' }))
    await screen.findByRole('heading', { name: 'Preview diff' })
    await user.click(screen.getByTestId('publish-button'))
    expect(await screen.findByTestId('publish-message')).toHaveTextContent('Please retry')
    expect(screen.getByLabelText('Request ID')).toHaveValue(id)
    await user.click(screen.getByTestId('publish-button'))
    expect(await screen.findByTestId('publish-message')).toHaveTextContent(/publish accepted/i)
    // preview + failed publish + retry publish
    expect(requests[1]).toEqual(requests[2])
    expect(requests[1].requestId).toBe(id)
    expect(screen.getByLabelText('Request ID')).not.toHaveValue(id)
  })

  it('keeps the legacy split status group and committed revision usable', async () => {
    const requests = setup(() => ({ releaseGroup: 'green', committedRevision: 'legacy-base', converged: true }))
    const user = await openPublish()
    expect(screen.getByLabelText('Release group')).toHaveValue('green')
    await showAdvanced(user)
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

  it('requires preview before publish and does not invent an unrelated group selection', async () => {
    const requests = setup(() => ({ releaseGroups: [{ ...blue, releaseGroup: 'absent' }] }))
    const user = await openPublish()
    expect(screen.getByTestId('publish-button')).toBeDisabled()
    await user.click(screen.getByRole('button', { name: 'Preview' }))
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
