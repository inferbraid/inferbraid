import { render, screen, fireEvent } from '@testing-library/react'
import { describe, it, expect, vi } from 'vitest'
import { AdminClient } from './api/client'
import { ExecutionEvidence } from './components/ExecutionEvidence'
import { PluginDeclarations } from './components/PluginDeclarations'
import { PluginMountSelector } from './components/common/PluginMountSelector'
import { QuickConnectDrawer } from './components/models/QuickConnectDrawer'
import { entryAddress } from './lib/entryAddress'
import { approvedSchema } from './lib/pluginSchema'
import { formatCanonicalHashRoute, parseHashRoute } from './lib/hashRoute'
import type { Capabilities } from './lib/capabilities'

const scope = { namespace: 'ns', releaseGroup: 'blue', requestId: 'r' }
const plugin = { name: 'rate', version: 'v1', key: 'rate@v1', category: 'l1', runtime: 'grpc',
  publishable: true, stages: ['RequestAdmit'], schemaStatus: 'approved', sensitivePolicy: 'deny', configSchema: { type: 'object' } }
const access = {
  asOf: new Date(Date.now() - 1000).toISOString(), expiresAt: new Date(Date.now() + 60000).toISOString(),
  features: { 'telemetry.executions': { supported: true, enabled: true, queryable: true, actions: ['telemetry.logs.read'],
    namespaces: ['ns'], releaseGroups: ['blue'], allNamespaces: false, allReleaseGroups: false,
    filters: [], applied: true, sourceVersion: null, coverage: null, watermark: null, dropped: null, reason: null } },
} as Capabilities

describe('scoped execution and declarations', () => {
  it('preserves the external port and route prefix without accepting credentials or wildcards', () => {
    const entry = { listener: 'data', entryHost: 'model.example.test', prefix: '/chat/' }
    expect(entryAddress('https://localhost:9443', entry)).toBe('https://model.example.test:9443/chat')
    expect(entryAddress('https://user:pass@localhost', entry)).toBeUndefined()
    expect(entryAddress('https://localhost', { ...entry, entryHost: '*.example.test' })).toBeUndefined()
    expect(parseHashRoute(formatCanonicalHashRoute({ view: 'releases', releaseGroup: 'blue' })).releaseGroup).toBe('blue')
  })

  it('does not send denied lookups and rejects a mixed response', async () => {
    const fetchImpl = vi.fn(async () => Response.json({ items: [{ ...scope, namespace: 'other', implementationId: 'hidden-marker' }] }))
    const client = new AdminClient({ fetchImpl })
    render(<ExecutionEvidence client={client} access={access} initial={{ ...scope, namespace: 'other' }} />)
    expect(screen.queryByText('Look up execution')).toBeNull()
    expect(fetchImpl).not.toHaveBeenCalled()
    fireEvent.change(screen.getByLabelText('Namespace'), { target: { value: 'ns' } })
    fireEvent.click(screen.getByText('Look up execution'))
    expect(await screen.findByText(/Query failed/)).toBeInTheDocument()
    expect(screen.queryByText(/hidden-marker/)).toBeNull()
    expect(fetchImpl).toHaveBeenCalledWith('/admin/v1/telemetry/executions?namespace=ns&releaseGroup=blue&requestId=r', expect.anything())
  })

  it('sends flat conditional writes and preserves the impact scope', async () => {
    const fetchImpl = vi.fn(async (_url: RequestInfo | URL, init?: RequestInit) =>
      init?.method === 'DELETE' ? new Response(null, { status: 204 }) : Response.json({}))
    const client = new AdminClient({ fetchImpl })
    await client.pluginImpact('ns', 'rate', 'v1', 'blue')
    await client.putPluginVersion('ns', 'rate', { version: 'v1' }, 'rev')
    await client.deletePluginVersion('ns', 'rate', 'v1', 'rev')
    const path = '/admin/v1/namespaces/ns/plugins/rate/versions/v1'
    expect(fetchImpl.mock.calls.map(([url]) => url)).toEqual([path + '/impact?releaseGroup=blue', path, path])
    expect(fetchImpl.mock.calls[1][1]?.body).toBe('{"version":"v1"}')
    for (const [, init] of fetchImpl.mock.calls.slice(1)) expect(new Headers(init?.headers).get('If-Match')).toBe('rev')
    await expect(client.getPluginVersion('..', 'x', 'v')).rejects.toThrow()
    expect(fetchImpl).toHaveBeenCalledTimes(3)
  })

  it('requires a reload after conflict without retrying the write', async () => {
    const current = { meta: { namespace: 'ns', name: 'rate', revision: 'r1', source: { kind: 'api' } },
      spec: { version: 'v1', implementationId: 'impl' } }
    const fetchImpl = vi.fn(async (url: RequestInfo | URL, init?: RequestInit) => {
      if (init?.method === 'PUT') return Response.json({ code: 'conflict' }, { status: 412 })
      return Response.json(String(url).includes('/impact') ? { inUse: true, items: [] } : current)
    })
    render(<PluginDeclarations client={new AdminClient({ fetchImpl })} versions={[current]} catalog={[plugin]} refresh={vi.fn()} />)
    fireEvent.click(screen.getByText('ns/rate@v1'))
    fireEvent.change(screen.getByLabelText('releaseGroup'), { target: { value: 'blue' } })
    fireEvent.click(screen.getByText('Load declaration and impact'))
    fireEvent.change(await screen.findByLabelText('Implementation ID'), { target: { value: 'next' } })
    expect(screen.queryByText('Delete draft')).toBeNull()
    fireEvent.click(screen.getByText('Save draft'))
    fireEvent.click(await screen.findByText('Reload and review'))
    expect(await screen.findByLabelText('Implementation ID')).toHaveValue('impl')
    expect(fetchImpl.mock.calls.filter(([, init]) => init?.method === 'PUT')).toHaveLength(1)
  })

  it('reorders entire mounts and fails closed on unknown policy', () => {
    expect(approvedSchema({ ...plugin, sensitivePolicy: 'unknown' })).toBeFalsy()
    expect(approvedSchema({ ...plugin, schemaStatus: undefined })).toBeFalsy()
    expect(approvedSchema({ ...plugin, configSchema: { $ref: 'https://example.test/schema' } })).toBeFalsy()
    const mounts = [{ active: 'rate@v1', mountId: 'a' }, { active: 'limit@v1', mountId: 'b' }]
    const onChange = vi.fn()
    render(<PluginMountSelector label="Admission" category="l1" stages={['RequestAdmit']} mounts={mounts}
      catalog={[plugin, { ...plugin, name: 'limit', key: 'limit@v1' }]} onChange={onChange} />)
    fireEvent.click(screen.getByText('Move down'))
    expect(onChange).toHaveBeenCalledWith([mounts[1], mounts[0]])
  })
})

describe('scoped release verification', () => {
  it.each([
    [undefined, 'r1', 'Committed at r1 · application unknown'],
    [false, 'r1', 'Committed at r1 · not converged'],
    [true, 'r1', 'Entry and route applied at r1'],
    [true, 'r2', 'No matching evidence in this history page.'],
  ] as const)('checks explicit convergence %s and current group revision %s', async (converged, committedRevision, expected) => {
    const feature = access.features['telemetry.executions']
    const grant = { ...access, features: {
      'status.read': { ...feature, actions: ['status.read'] },
      'releases.read': { ...feature, actions: ['releases.read'] },
    } }
    const fetchImpl = vi.fn(async (url: RequestInfo | URL) => {
      if (String(url).startsWith('/admin/v1/releases?')) return Response.json({
        releaseGroup: 'blue', items: [{ releaseGroup: 'blue', candidateRevision: 'r1', state: 'Converged',
          committedAt: '2026-01-01T00:00:00Z', selections: [
            { namespace: 'ns', kind: 'Entry', name: 'chat', revision: 'e' },
            { namespace: 'ns', kind: 'ModelRoute', name: 'model', revision: 'm' },
          ] }],
      })
      return Response.json({ releaseGroup: 'blue', committedRevision, converged })
    })
    const client = new AdminClient({ fetchImpl }).forSession(grant, vi.fn(), () => true)
    await expect(client.getStatus('red')).rejects.toMatchObject({ status: 403 })
    expect(fetchImpl).not.toHaveBeenCalled()
    render(<QuickConnectDrawer client={client} onClose={vi.fn()} dataBaseUrl="http://localhost:8000" row={{
      namespace: 'ns', releaseGroup: 'blue', entryId: 'chat', entryHost: 'chat.example.test', listener: 'data',
      entryRevision: 'e', revision: 'm', routeName: 'model', routeKey: 'model', model: 'model',
      pools: [], l1Summary: [], operationId: 'openai.chat', published: false, committedRevision: 'r1',
    }} />)
    fireEvent.click(screen.getByText('Verify release'))
    expect(await screen.findByText(text => text.startsWith(expected))).toBeInTheDocument()
    expect(fetchImpl.mock.calls.map(([url]) => url)).toEqual([
      '/admin/v1/releases?releaseGroup=blue&limit=50', '/admin/v1/release-groups/blue/status',
    ])
  })
})

it('rejects a form submission when execution collection is disabled', () => {
  const client = new AdminClient({ fetchImpl: vi.fn() })
  const lookup = vi.spyOn(client, 'executions')
  const feature = { ...access.features['telemetry.executions'], enabled: false }
  const grant = { ...access, features: { 'telemetry.executions': feature } }
  render(<ExecutionEvidence client={client} access={grant} initial={scope} />)
  expect(screen.getByRole('status')).toHaveTextContent('Execution collection disabled')
  fireEvent.submit(screen.getByLabelText('Namespace').closest('form')!)
  expect(lookup).not.toHaveBeenCalled()
})
