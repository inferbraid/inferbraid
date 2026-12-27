import { act, fireEvent, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { aggregateModelGroups, ModelsHubPage } from '../../pages/ModelsHubPage'
import { AdminClient } from '../../api/client'
import type { Entry, ModelRoute, ResourceSelection, Status } from '../../api/types'

const meta = (namespace: string, name: string, revision = 'rev-1') => ({
  namespace, name, revision, source: { kind: 'api' },
})

const entries: Entry[] = [
  {
    meta: meta('default', 'chat'),
    spec: {
      releaseGroup: 'default', listener: 'http', host: 'api.example.com', pathPrefix: '/v1',
      matchMode: 'prefix', protocol: { active: 'openai-chat@builtin' },
    },
  },
]

const routes: ModelRoute[] = [
  {
    meta: meta('default', 'demo-model', 'rev-route-1'),
    entryId: 'chat',
    spec: {
      model: 'demo-model', operationId: 'openai.chat',
      targets: [{ pool: 'gpu-pool', weight: 100 }, { pool: 'backup', weight: 0 }],
      l1Pipeline: { match: [{ active: 'weighted@builtin' }] },
    },
  },
  {
    meta: meta('default', 'draft-model', 'rev-route-2'),
    entryId: 'chat',
    spec: {
      model: 'draft-model', operationId: 'openai.responses',
      targets: [{ pool: 'external-openai', weight: 100 }],
      l1Pipeline: {},
    },
  },
]

const status: Status = {
  releaseGroups: [{ releaseGroup: 'default', desiredRevision: 'base-1', converged: true }],
}

const liveSelections: ResourceSelection[] = [
  { namespace: 'default', kind: 'entry', name: 'chat', revision: 'rev-1' },
  { namespace: 'default', kind: 'route', name: 'demo-model', revision: 'rev-route-1' },
]

describe('Models Hub', () => {
  beforeEach(() => {
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText: vi.fn().mockResolvedValue(undefined) },
    })
  })
  afterEach(() => vi.unstubAllGlobals())

  it('groups by entry and namespace, keeps missing selections unverified, and shows operation, weights, L1 summary', () => {
    render(<ModelsHubPage entries={entries} routes={routes} status={status} liveSelections={liveSelections} dataBaseUrl="http://gw.test:18080" />)
    expect(screen.getByTestId('models-hub-group-default-chat')).toBeInTheDocument()
    const published = screen.getByTestId('model-row-demo-model')
    expect(within(published).getByTestId('model-state-demo-model')).toHaveTextContent('Applied')
    expect(published).toHaveTextContent('openai.chat')
    expect(published).toHaveTextContent('gpu-pool · 100')
    expect(published).toHaveTextContent('backup · 0 (failover)')
    expect(published).toHaveTextContent('match:weighted@builtin')
    expect(screen.getByTestId('model-state-draft-model')).toHaveTextContent('Unverified')
    expect(screen.getByTestId('model-row-draft-model')).toHaveTextContent('openai.responses')
  })

  it('opens Quick Connect with compatible tabs and copies the generated code', async () => {
    const user = userEvent.setup()
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } })
    render(<ModelsHubPage entries={entries} routes={routes} status={status} liveSelections={liveSelections} dataBaseUrl="http://gw.test:18080" />)
    await user.click(screen.getByTestId('quick-connect-demo-model'))
    const drawer = screen.getByTestId('quick-connect-drawer')
    expect(drawer).toHaveTextContent('http://gw.test:18080')
    for (const id of ['curl', 'python', 'node']) {
      expect(screen.getByTestId(`connect-tab-${id}`)).toHaveAttribute('aria-selected', id === 'curl' ? 'true' : 'false')
    }
    expect(screen.getByTestId('connect-code')).toHaveTextContent('demo-model')
    await user.click(screen.getByTestId('connect-tab-python'))
    expect(screen.getByTestId('connect-code')).toHaveTextContent('from openai import OpenAI')
    await user.click(screen.getByTestId('connect-tab-node'))
    expect(screen.getByTestId('connect-code')).toHaveTextContent("import OpenAI from 'openai'")
    expect(screen.queryByTestId('connect-tab-claude')).toBeNull()
    await user.click(screen.getByTestId('copy-connect-code'))
    expect(await screen.findByText('Copied')).toBeInTheDocument()
    expect(writeText).toHaveBeenCalledWith(expect.stringContaining('client.chat.completions.create'))
  })

  it('carries the model into the playground when Try in playground is used', async () => {
    const user = userEvent.setup()
    const onOpenPlayground = vi.fn()
    render(
      <ModelsHubPage
        entries={entries}
        routes={routes}
        status={status}
        liveSelections={liveSelections}
        onOpenPlayground={onOpenPlayground}
        dataBaseUrl="http://gw.test:18080"
      />,
    )
    await user.click(screen.getByTestId('try-in-playground-draft-model'))
    expect(onOpenPlayground).toHaveBeenCalledWith(expect.objectContaining({ model: 'draft-model', operationId: 'openai.responses' }))
    await user.click(screen.getByTestId('quick-connect-demo-model'))
    await user.click(screen.getByTestId('connect-try-playground'))
    expect(onOpenPlayground).toHaveBeenLastCalledWith(expect.objectContaining({ model: 'demo-model', operationId: 'openai.chat' }))
  })
})

it('shows the vector endpoint and never offers Chat for unsupported operations', async () => {
  const user = userEvent.setup()
  const route = (model: string, operationId: string) => ({
    ...routes[0], meta: meta('default', model), spec: { ...routes[0].spec, model, operationId },
  })
  render(<ModelsHubPage entries={[{ ...entries[0], spec: { ...entries[0].spec, pathPrefix: '/vec' } }]} routes={[route('vector', 'openai.embeddings'), route('rank', 'rerank.v1')]}
    dataBaseUrl="https://gw.example.test" onOpenPlayground={vi.fn()} />)
  await user.click(screen.getByTestId('quick-connect-vector'))
  expect(screen.getByTestId('connect-code')).toHaveTextContent('https://api.example.com/vec/v1/embeddings')
  expect(screen.getByTestId('connect-code')).not.toHaveTextContent('messages')
  await user.keyboard('{Escape}')
  expect(screen.queryByTestId('try-in-playground-rank')).toBeNull()
  await user.click(screen.getByTestId('quick-connect-rank'))
  expect(screen.getByTestId('quick-connect-drawer')).toHaveTextContent('unavailable for this operation')
  expect(screen.queryByTestId('copy-connect-code')).toBeNull()
  expect(screen.queryByTestId('connect-try-playground')).toBeNull()
})

function verificationClient() {
  const client = new AdminClient({ fetchImpl: vi.fn() })
  vi.spyOn(client, 'can').mockReturnValue(true)
  const history = vi.spyOn(client, 'listReleaseHistory').mockResolvedValue({
    releaseGroup: 'default',
    items: [{
      id: 'release', state: 'Converged', baseRevision: '', planDigest: 'digest',
      committedAt: '2026-01-01T00:00:00Z', candidateRevision: 'base-1', releaseGroup: 'default',
      selections: [...liveSelections, { namespace: 'default', kind: 'ModelRoute', name: 'draft-model', revision: 'old' }],
    }],
  })
  const current = vi.spyOn(client, 'getStatus').mockResolvedValue(status)
  return { client, history, current }
}

it('counts only verified revisions and reuses the scoped selection without per-row requests', async () => {
  const { client, history, current } = verificationClient()
  const other = { ...entries[0], meta: meta('other', 'chat') }
  const props = { entries: [...entries, other], routes: [...routes, {
    ...routes[0], meta: meta('other', 'demo-model', 'rev-route-1'), spec: { ...routes[0].spec, model: 'other' },
  }], client, status }
  const page = render(<ModelsHubPage {...props} />)
  expect(screen.getByText('Unverified 3')).toBeVisible()
  fireEvent.click(screen.getByTestId('quick-connect-demo-model'))
  expect(history).not.toHaveBeenCalled()
  fireEvent.click(screen.getByText('Verify release'))
  expect(await screen.findByText('Applied 1')).toBeInTheDocument()
  expect(screen.getByText('Draft 1')).toBeInTheDocument()
  expect(screen.getByTestId('model-state-other')).toHaveTextContent('Unverified')
  expect(current).toHaveBeenCalledTimes(1)
  expect(history).toHaveBeenCalledTimes(1)
  current.mockResolvedValueOnce({ releaseGroups: [{ releaseGroup: 'default', desiredRevision: 'base-2', converged: true }] })
  fireEvent.click(screen.getByText('Verify release'))
  await screen.findByText(text => text.startsWith('No matching evidence'))
  expect(screen.getByText('Unverified 3')).toBeInTheDocument()
  fireEvent.click(screen.getByText('Verify release'))
  await screen.findByText('Applied 1')
  page.rerender(<ModelsHubPage {...props} status={{ releaseGroups: [{ releaseGroup: 'default', desiredRevision: 'base-1', converged: false }] }} />)
  expect(screen.getByText('Unverified 3')).toBeInTheDocument()
  page.rerender(<ModelsHubPage {...props} />)
  expect(screen.getByText('Unverified 3')).toBeInTheDocument()
})

it('discards a late verification after the route revision changes', async () => {
  const { client, current } = verificationClient()
  let finish!: (value: Status) => void
  current.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
  const props = { client, status, entries, routes, initialModel: 'demo-model' }
  const page = render(<ModelsHubPage {...props} />)
  await act(async () => { fireEvent.click(screen.getByText('Verify release')) })
  page.rerender(<ModelsHubPage {...props} routes={[{ ...routes[0], meta: meta('default', 'demo-model', 'new') }]} />)
  await act(async () => { finish(status) })
  expect(screen.getByTestId('model-state-demo-model')).toHaveTextContent('Unverified')
  expect(screen.queryByText(text => text.startsWith('Entry and route applied'))).toBeNull()
})

it('does not reuse application evidence across entry revisions, release groups or incomplete history', async () => {
  const { client, history } = verificationClient()
  const props = { client, entries, routes, status, initialModel: 'demo-model' }
  const page = render(<ModelsHubPage {...props} />)
  fireEvent.click(screen.getByText('Verify release'))
  await screen.findByText('Applied 1')
  page.rerender(<ModelsHubPage {...props} entries={[{ ...entries[0], meta: meta('default', 'chat', 'changed') }]} />)
  expect(screen.getByText('Unverified 2')).toBeInTheDocument()
  history.mockResolvedValueOnce({ releaseGroup: 'default', items: [] })
  fireEvent.click(screen.getByText('Verify release'))
  await screen.findByText(text => text.startsWith('No matching evidence'))
  expect(screen.getByText('Unverified 2')).toBeInTheDocument()
  page.rerender(<ModelsHubPage {...props} />)
  fireEvent.click(screen.getByText('Verify release'))
  await screen.findByText('Applied 1')
  page.rerender(<ModelsHubPage {...props} entries={[{ ...entries[0], spec: { ...entries[0].spec, releaseGroup: 'other' } }]}
    status={{ releaseGroups: [{ releaseGroup: 'other', desiredRevision: 'base-1', converged: true }] }} />)
  expect(screen.getByText('Unverified 2')).toBeInTheDocument()
  fireEvent.click(screen.getByText('Verify release'))
  await screen.findByText(text => text.startsWith('No matching evidence'))
  expect(screen.getByText('Unverified 2')).toBeInTheDocument()
})

it('requires reselection when the previously chosen route revision disappears', () => {
  const selected = aggregateModelGroups(entries, routes)[0].rows[0]
  const updated = routes.map(route => ({ ...route, meta: { ...route.meta, revision: 'replacement' } }))
  render(<ModelsHubPage entries={entries} routes={updated} initialRow={selected} />)
  expect(screen.getByRole('status')).toHaveTextContent('Select a route again')
  expect(screen.queryByTestId('connect-code')).toBeNull()
})
