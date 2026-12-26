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

  it('provides a minimal PUT example and manual steps without editing or sending anything', () => {
    const fetchImpl = vi.fn()
    const client = new AdminClient({ fetchImpl })
    render(<PluginDeclarations {...props} client={client} previewReady canMount={() => true} />)
    expect(screen.getByText('PUT /admin/v1/namespaces/demo/plugins/my-score/versions/v1')).toBeInTheDocument()
    expect(screen.getByLabelText('releaseGroup')).toHaveValue('blue')
    const body = screen.getByLabelText('PluginVersion JSON') as HTMLTextAreaElement
    expect(body.readOnly).toBe(true)
    expect(JSON.parse(body.value)).toEqual({ carrier: 'grpc', category: 'l2', stages: ['Score'], implementationId: 'example/score/1' })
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
