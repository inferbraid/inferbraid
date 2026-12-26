import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { AdminClient } from './api/client'
import { PluginDeclarations } from './components/PluginDeclarations'
import { PluginCenterPage } from './pages/PluginCenterPage'
import { LocaleProvider, LOCALE_STORAGE_KEY } from './i18n'

const score = {
  name: 'my-score', version: 'v1', key: 'my-score@v1', category: 'l2', runtime: 'grpc',
  publishable: true, stages: ['Score'], schemaStatus: 'missing', sensitivePolicy: 'unknown',
  implementationId: 'example/score/1', note: 'private.sock', configSchema: { password: 'secret' },
}
const props = {
  versions: [], catalog: [score], refresh: vi.fn(), selected: score, namespaces: ['demo'], groups: ['blue'],
}

describe('external plugin guide', () => {
  it('passes the selected catalog entry and hides registration when read access is absent', () => {
    const onSelect = vi.fn()
    const panel = <PluginCenterPage plugins={[score]} registeredCount={0} onOpenView={vi.fn()} onSelect={onSelect} />
    const { rerender } = render(panel)
    fireEvent.click(screen.getByText('Review declaration'))
    expect(onSelect).toHaveBeenCalledWith(score)
    rerender(<PluginCenterPage {...panel.props} canRead={false} canMount={() => false} />)
    expect(screen.queryByText('Review declaration')).toBeNull()
    expect(screen.queryByTestId('register-plugin-version')).toBeNull()
    expect(screen.queryByText('Go to mount page')).toBeNull()
  })

  it('searches by stage in the center and only offers publishable gRPC declarations', () => {
    const plugins = [score,
      { ...score, key: 'healthy@builtin', name: 'healthy', runtime: 'builtin', version: 'builtin', stages: ['Filter'] },
      { ...score, key: 'pending@v1', name: 'pending', publishable: false }]
    const { unmount } = render(<PluginCenterPage plugins={plugins} registeredCount={0} onOpenView={vi.fn()} />)
    fireEvent.change(screen.getByRole('searchbox'), { target: { value: 'sCoRe' } })
    fireEvent.change(screen.getByLabelText('Filter by status'), { target: { value: 'Publishable' } })
    expect(screen.getByTestId('plugin-card-my-score@v1')).toBeInTheDocument()
    expect(screen.queryByTestId('plugin-card-healthy@builtin')).toBeNull()
    expect(screen.queryByTestId('plugin-card-pending@v1')).toBeNull()
    unmount()
    render(<PluginDeclarations {...props} client={new AdminClient()} catalog={plugins} />)
    expect(screen.getByRole('option', { name: 'my-score@v1' })).toBeInTheDocument()
    expect(screen.queryByRole('option', { name: 'healthy@builtin' })).toBeNull()
    expect(screen.queryByRole('option', { name: 'pending@v1' })).toBeNull()
    expect(screen.getByLabelText('PluginVersion JSON').closest('details')).not.toHaveAttribute('open')
  })

  it('provides a minimal PUT example and manual steps without editing or sending anything', () => {
    const fetchImpl = vi.fn()
    const client = new AdminClient({ fetchImpl })
    render(<PluginDeclarations {...props} client={client} previewReady canMount={() => true} />)
    expect(screen.getByText('PUT /admin/v1/namespaces/demo/plugins/my-score/versions/v1')).toBeInTheDocument()
    expect(screen.getByLabelText('releaseGroup')).toHaveValue('blue')
    const body = screen.getByLabelText('PluginVersion JSON') as HTMLTextAreaElement
    expect(body.readOnly).toBe(true)
    expect(JSON.parse(body.value)).toEqual({ version: 'v1', carrier: 'grpc', category: 'l2', stages: ['Score'], implementationId: 'example/score/1' })
    expect(screen.queryByText('New declaration')).toBeNull()
    expect(screen.getByText(/l2Pipeline.score/)).toBeInTheDocument()
    expect(screen.getByText('Go to mount page')).toHaveAttribute('href', expect.stringContaining('pool'))
    expect(screen.getByText('Preview & publish')).toBeInTheDocument()
    expect(screen.getByText('Verify convergence')).toHaveAttribute('href', expect.stringContaining('blue'))
    fireEvent.change(screen.getByLabelText('version'), { target: { value: 'v2' } })
    expect(screen.queryByLabelText('PluginVersion JSON')).toBeNull()
    expect(fetchImpl).not.toHaveBeenCalled()
  })

  it('keeps scope ambiguous and denies write, unsafe identity and externally owned drafts', () => {
    const client = new AdminClient()
    const { rerender } = render(<PluginDeclarations {...props} client={client} groups={['blue', 'green']} />)
    expect(screen.getByLabelText('releaseGroup')).toHaveValue('')
    vi.spyOn(client, 'can').mockImplementation(action => action !== 'plugins.write')
    fireEvent.change(screen.getByLabelText('releaseGroup'), { target: { value: 'blue' } })
    expect(screen.getByText(/plugins.write/)).toBeInTheDocument()
    expect(screen.queryByLabelText('PluginVersion JSON')).toBeNull()
    vi.restoreAllMocks()
    rerender(<PluginDeclarations {...props} client={client} catalog={[{ ...score, implementationId: '/tmp/private.sock' }]} />)
    expect(screen.queryByLabelText('PluginVersion JSON')).toBeNull()
    const meta = { namespace: 'demo', name: score.name, revision: 'r1', source: { kind: 'crd' } }
    rerender(<PluginDeclarations {...props} client={client} versions={[{ meta, spec: { version: 'v1' } }]} />)
    expect(screen.getByText(/Managed externally/)).toBeInTheDocument()
    expect(screen.queryByLabelText('PluginVersion JSON')).toBeNull()
  })

  it('localizes guidance and clears evidence on group changes', async () => {
    const client = new AdminClient({ fetchImpl: vi.fn(async url => Response.json(String(url).includes('/impact')
      ? { inUse: true, items: [] }
      : { meta: { namespace: 'demo', name: score.name, revision: 'r1', source: { kind: 'api' } }, spec: score })) })
    localStorage.setItem(LOCALE_STORAGE_KEY, 'zh-CN')
    try {
      render(<LocaleProvider><PluginDeclarations {...props} client={client} /></LocaleProvider>)
      fireEvent.click(screen.getByText('加载声明和影响范围'))
      expect(await screen.findByText(/已引用/)).toBeInTheDocument()
      expect(screen.getByText(/运行情况未知/)).toBeInTheDocument()
      fireEvent.change(screen.getByLabelText('发布组'), { target: { value: 'green' } })
      expect(screen.queryByText(/已引用/)).toBeNull()
      expect(screen.getByLabelText('名称')).toHaveValue('my-score')
    } finally {
      localStorage.removeItem(LOCALE_STORAGE_KEY)
    }
  })
})

describe('metadata-only registration', () => {
  const missing = () => Response.json({ code: 'not_found', message: 'not found' }, { status: 404 })
  const spec = { version: 'v1', category: 'l2', carrier: 'grpc', implementationId: score.implementationId, stages: ['Score'] }
  const existing = { meta: { namespace: 'demo', name: score.name, revision: 'r1', source: { kind: 'api' } }, spec }
  const load = () => fireEvent.click(screen.getByText('Load declaration and impact'))
  const create = 'Create metadata draft'

  it.each(['missing', 'unapproved'])('checks absence and confirms a single create-only PUT for %s', async schemaStatus => {
    const fetchImpl = vi.fn(async (_url: RequestInfo | URL, init?: RequestInit) =>
      init?.method === 'PUT' ? Response.json(existing) : missing())
    const confirm = vi.spyOn(window, 'confirm').mockReturnValueOnce(false).mockReturnValueOnce(true)
    try {
      const catalog = [{ ...score, schemaStatus, socket: '/tmp/private.sock', permissions: ['write'], config: 'secret' }]
      render(<PluginDeclarations {...props} catalog={catalog} client={new AdminClient({ fetchImpl })} canMount={() => true} />)
      expect(screen.queryByText(create)).toBeNull()
      load()
      fireEvent.click(await screen.findByText(create))
      expect(fetchImpl).toHaveBeenCalledTimes(1)
      fireEvent.click(screen.getByText(create))
      expect(await screen.findByText(/Metadata draft created/)).toBeInTheDocument()
      expect(confirm).toHaveBeenCalledWith(expect.stringContaining('demo/my-score@v1'))
      expect(fetchImpl).toHaveBeenCalledTimes(2)
      const [url, request] = fetchImpl.mock.calls[1]
      expect(String(url)).toMatch(/\/admin\/v1\/namespaces\/demo\/plugins\/my-score\/versions\/v1$/)
      expect(new Headers(request?.headers).has('If-Match')).toBe(false)
      expect(JSON.parse(String(request?.body))).toEqual(spec)
      expect(screen.queryByText(create)).toBeNull()
      expect(screen.queryByLabelText('Implementation ID')).toBeNull()
      expect(screen.getByText('Go to mount page')).toBeInTheDocument()
    } finally {
      confirm.mockRestore()
    }
  })

  it.each([409, 412])('requires reload after %i and keeps the winning declaration read-only', async status => {
    const fetchImpl = vi.fn().mockResolvedValueOnce(missing())
      .mockResolvedValueOnce(Response.json({ code: 'conflict' }, { status }))
      .mockResolvedValueOnce(Response.json(existing))
      .mockResolvedValueOnce(Response.json({ inUse: false, items: [] }))
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(true)
    try {
      render(<PluginDeclarations {...props} client={new AdminClient({ fetchImpl })} />)
      load()
      fireEvent.click(await screen.findByText(create))
      const reload = await screen.findByText('Reload and review')
      expect(screen.queryByText(create)).toBeNull()
      fireEvent.click(reload)
      await screen.findByText(/No reported references/)
      expect(screen.queryByText(create)).toBeNull()
      expect(screen.queryByText('Delete draft')).toBeNull()
      expect(screen.queryByText('Save draft')).toBeNull()
      expect(fetchImpl.mock.calls.filter(([, init]) => init.method === 'PUT')).toHaveLength(1)
    } finally {
      confirm.mockRestore()
    }
  })

  it('invalidates the checked identity on catalog, policy or scope changes', async () => {
    const fetchImpl = vi.fn(async () => missing())
    const client = new AdminClient({ fetchImpl })
    const { rerender } = render(<PluginDeclarations {...props} client={client} />)
    load()
    await screen.findByText(create)
    for (const catalog of [[score, score], [{ ...score, key: 'other@v1' }], [{ ...score, publishable: false }],
      [{ ...score, schemaStatus: 'invalid' }], [{ ...score, sensitivePolicy: undefined }],
      [{ ...score, schemaStatus: undefined }], [{ ...score, implementationId: 'different' }]]) {
      rerender(<PluginDeclarations {...props} client={client} catalog={catalog} />)
      expect(screen.queryByText(create)).toBeNull()
    }
    rerender(<PluginDeclarations {...props} client={client} />)
    fireEvent.change(screen.getByLabelText('namespace'), { target: { value: 'next' } })
    expect(screen.queryByText(create)).toBeNull()
    expect(fetchImpl).toHaveBeenCalledTimes(1)
  })

  it.each([{ schemaStatus: 'invalid' }, { sensitivePolicy: undefined }, { schemaStatus: undefined },
    { sensitivePolicy: 'deny' }, { runtime: 'builtin' }, { key: 'other@v1' }])(
    'refuses an ineligible entry even after a not-found response %o', async patch => {
      const client = new AdminClient({ fetchImpl: vi.fn(async () => missing()) })
      render(<PluginDeclarations {...props} client={client} catalog={[{ ...score, ...patch }]} />)
      load()
      await screen.findByText(/Declaration not found/)
      expect(screen.queryByText(create)).toBeNull()
      expect(screen.queryByLabelText('PluginVersion JSON')).toBeNull()
    })

  it('offers default namespace explicitly and requires a group and write access', async () => {
    const client = new AdminClient({ fetchImpl: vi.fn(async () => missing()) })
    vi.spyOn(client, 'can').mockImplementation(action => action !== 'plugins.write')
    render(<PluginDeclarations {...props} client={client} namespaces={[]} groups={[]} />)
    fireEvent.click(screen.getByText('Use namespace default'))
    expect(screen.getByLabelText('namespace')).toHaveValue('default')
    expect(screen.queryByText('Load declaration and impact')).toBeNull()
    fireEvent.change(screen.getByLabelText('releaseGroup'), { target: { value: 'blue' } })
    load()
    await screen.findByText(/Declaration not found/)
    expect(screen.queryByText(create)).toBeNull()
    expect(screen.queryByLabelText('PluginVersion JSON')).toBeNull()
  })
})
