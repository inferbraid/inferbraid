import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { ReleaseHistoryTab } from './ReleaseHistoryTab'
import { PublishPanel } from '../PublishPanel'
import { AdminAPIError, type AdminClient } from '../../api/client'
import type { PreviewResponse, Release, ReleaseHistoryItem, ResourceSelection, Status } from '../../api/types'

function defer<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>(done => { resolve = done })
  return { promise, resolve }
}

const status: Status = {
  releaseGroups: [{ releaseGroup: 'default', desiredRevision: 'base-1', converged: true }],
}

const selections: ResourceSelection[] = [
  { namespace: 'default', kind: 'entry', name: 'chat', revision: 'rev-entry-1' },
  { namespace: 'default', kind: 'route', name: 'demo-model', revision: 'rev-route-1' },
]
const currentSelections: ResourceSelection[] = [
  { namespace: 'default', kind: 'entry', name: 'chat', revision: 'rev-entry-2' },
  { namespace: 'default', kind: 'route', name: 'demo-model', revision: 'rev-route-1' },
  { namespace: 'default', kind: 'pool', name: 'gpu-pool', revision: 'rev-pool-1' },
]

const items: ReleaseHistoryItem[] = [
  {
    id: 'rel-1', releaseGroup: 'default', baseRevision: '',
    candidateRevision: 'cand-1', planDigest: 'sha256:abc', state: 'Converged',
    committedAt: '2026-12-12T09:00:00Z', selections,
  },
]

const preview: PreviewResponse = { previewRef: 'ref-1', issues: null, diff: { summary: 'rollback' } }

function clientStub(overrides: Record<string, unknown> = {}): AdminClient {
  return {
    listReleaseHistory: vi.fn().mockResolvedValue({ releaseGroup: 'default', items }),
    previewRelease: vi.fn().mockResolvedValue(preview),
    getReleaseRequest: vi.fn(),
    createRelease: vi.fn(async input => ({ ...input, id: 'rel-rollback', candidateRevision: 'new', state: 'Warming' })),
    ...overrides,
  } as unknown as AdminClient
}

describe('Release history and rollback', () => {
  it('lists release fields, expands selections, and compares with the current plan', async () => {
    const user = userEvent.setup()
    const client = clientStub()
    render(<ReleaseHistoryTab client={client} status={status} currentSelections={currentSelections} />)
    const row = await screen.findByTestId('release-row-rel-1')
    expect(row).toHaveTextContent('rel-1')
    expect(row).toHaveTextContent('cand-1')
    expect(row).toHaveTextContent('sha256:abc')
    expect(row).toHaveTextContent('Converged')
    expect(screen.getByTestId('release-current-plan')).toHaveTextContent('base-1')
    await user.click(screen.getByTestId('expand-release-rel-1'))
    expect(screen.getByTestId('release-selections-rel-1')).toHaveTextContent('default/route/demo-model@rev-route-1')
    expect(screen.getByTestId('release-compare-rel-1')).toHaveTextContent('Revision changed')
    expect(screen.getByTestId('release-compare-rel-1')).toHaveTextContent('default/entry/chat rev-entry-1 → rev-entry-2')
  })

  it('rolls back only through preview then publish with the historical selections', async () => {
    const user = userEvent.setup()
    const client = clientStub()
    render(<ReleaseHistoryTab client={client} status={status} currentSelections={currentSelections} />)
    await screen.findByTestId('release-row-rel-1')
    await user.click(screen.getByTestId('expand-release-rel-1'))
    await user.click(screen.getByTestId('rollback-rel-1'))
    await waitFor(() => expect(client.previewRelease).toHaveBeenCalledWith({
      requestId: expect.any(String), releaseGroup: 'default', baseRevision: 'base-1', selections,
    }))
    expect(screen.getByTestId('rollback-preview-rel-1')).toBeInTheDocument()
    expect(client.createRelease).not.toHaveBeenCalled()
    await user.click(screen.getByTestId('publish-rollback-rel-1'))
    await waitFor(() => expect(client.createRelease).toHaveBeenCalled())
    expect(client.createRelease).toHaveBeenCalledWith({
      ...vi.mocked(client.previewRelease).mock.calls[0][0], previewRef: 'ref-1',
    })
    expect(await screen.findByTestId('rollback-published-rel-1')).toHaveTextContent('rel-rollback')
  })

  it('discards history arriving after a group switch and hides stale values on denial', async () => {
    const user = userEvent.setup()
    const deferred = defer<{ releaseGroup: string; items: ReleaseHistoryItem[] }>()
    const listReleaseHistory = vi.fn().mockReturnValueOnce(deferred.promise)
      .mockResolvedValueOnce({ releaseGroup: 'green', items: [{ ...items[0], id: 'green-id', releaseGroup: 'green' }] })
      .mockRejectedValueOnce(new AdminAPIError({ code: 'forbidden', status: 403, message: 'PRIVATE' }))
    render(<ReleaseHistoryTab client={clientStub({ listReleaseHistory })} status={{ releaseGroups: [
      ...status.releaseGroups!, { releaseGroup: 'green', desiredRevision: 'green-base', converged: false },
    ] }} />)
    await waitFor(() => expect(listReleaseHistory).toHaveBeenCalledTimes(1))
    await user.selectOptions(screen.getByRole('combobox'), 'green')
    await screen.findByTestId('release-row-green-id')
    await act(async () => deferred.resolve({ releaseGroup: 'default', items }))
    expect(screen.queryByTestId('release-row-rel-1')).toBeNull()
    await user.click(screen.getByText('Refresh history'))
    expect(await screen.findByRole('alert')).toHaveTextContent('Request permission')
    expect(document.body).not.toHaveTextContent(/green-id|green-base|PRIVATE/)
  })

  it.each([403, 409, 422])('consumes rollback confirmation on HTTP %s without fallback', async statusCode => {
    const user = userEvent.setup()
    const client = clientStub({
      createRelease: vi.fn().mockRejectedValue(new AdminAPIError({ code: 'rejected', message: 'PRIVATE', status: statusCode })),
    })
    render(<ReleaseHistoryTab client={client} status={status} currentSelections={currentSelections} />)
    await user.click(await screen.findByTestId('rollback-rel-1'))
    await user.dblClick(await screen.findByTestId('publish-rollback-rel-1'))
    expect(await screen.findByRole('alert')).not.toHaveTextContent('PRIVATE')
    expect(screen.queryByTestId('publish-rollback-rel-1')).toBeNull()
    expect(client.createRelease).toHaveBeenCalledTimes(1)
    expect(client.getReleaseRequest).not.toHaveBeenCalled()
    if (statusCode === 403) expect(document.body).not.toHaveTextContent(/cand-1|base-1|rev-entry/)
  })

  it('shows 422 dependency_unsatisfied explicitly and never writes a bypass rollback', async () => {
    const user = userEvent.setup()
    const client = clientStub({
      previewRelease: vi.fn().mockRejectedValue(new AdminAPIError({
        code: 'dependency_unsatisfied',
        message: 'declaration revision was removed',
        status: 422,
      })),
    })
    render(<ReleaseHistoryTab client={client} status={status} />)
    await screen.findByTestId('release-row-rel-1')
    await user.click(screen.getByTestId('expand-release-rel-1'))
    await user.click(screen.getByTestId('rollback-rel-1'))
    expect(await screen.findByTestId('rollback-422')).toHaveTextContent('422 dependency_unsatisfied')
    expect(screen.getByTestId('rollback-422')).toHaveTextContent('No bypass rollback was attempted.')
    expect(client.createRelease).not.toHaveBeenCalled()
  })
})

describe('Publish panel tabs and post-convergence actions', () => {
  const release: Release = {
    id: 'rel-1', requestId: 'req-1', releaseGroup: 'default', baseRevision: '',
    candidateRevision: 'cand-1', planDigest: 'digest', state: 'Converged',
  }
  const props = {
    status,
    release,
    onPreview: vi.fn().mockResolvedValue(preview),
    onPublish: vi.fn(),
    onRefreshRelease: vi.fn(),
    buildSelections: () => currentSelections,
  }

  it.each([
    { issues: null, plan: 'PRIVATE' },
    { ...preview, expiresAt: '2000-01-01T00:00:00Z' },
    { ...preview, diff: { selected: selections, summary: 'PRIVATE' } },
    { ...preview, issues: [{ code: 'blocked', message: 'PRIVATE' }] },
  ])('rejects legacy, stale, incomplete or blocked previews', async response => {
    const user = userEvent.setup()
    const publish = vi.fn()
    render(<PublishPanel {...props} client={clientStub()} onPreview={vi.fn().mockResolvedValue(response)} onPublish={publish} />)
    await user.click(screen.getByText('Preview'))
    expect(screen.getByTestId('publish-button')).toBeDisabled()
    expect(document.body).not.toHaveTextContent('PRIVATE')
    expect(publish).not.toHaveBeenCalled()
  })

  it('discards a late preview after the base changes, even when the original base returns', async () => {
    const user = userEvent.setup()
    const deferred = defer<PreviewResponse>()
    const panel = { ...props, client: clientStub(), onPreview: () => deferred.promise }
    const view = render(<PublishPanel {...panel} />)
    await user.click(screen.getByText('Preview'))
    view.rerender(<PublishPanel {...panel} status={{ releaseGroups: [
      { releaseGroup: 'default', desiredRevision: 'new', converged: false },
    ] }} />)
    view.rerender(<PublishPanel {...panel} />)
    await act(async () => deferred.resolve(preview))
    expect(screen.getByTestId('publish-button')).toBeDisabled()
  })

  it('recovers a lost response by the original key, rejects other groups and refreshes only by id', async () => {
    const user = userEvent.setup()
    const publish = vi.fn().mockRejectedValue(new Error('PRIVATE'))
    const client = clientStub({ getRelease: vi.fn() })
    render(<PublishPanel {...props} client={client} onPublish={publish} />)
    await user.click(screen.getByText('Preview'))
    await user.dblClick(screen.getByTestId('publish-button'))
    expect(publish).toHaveBeenCalledTimes(1)
    const original = { ...release, ...publish.mock.calls[0][0], id: 'recovered' }
    vi.mocked(client.getReleaseRequest).mockResolvedValueOnce({ ...original, releaseGroup: 'other', id: 'PRIVATE' })
      .mockResolvedValueOnce(original)
    await user.click(screen.getByText('Check original request'))
    expect(document.body).not.toHaveTextContent('PRIVATE')
    expect(screen.getByTestId('publish-button')).toBeDisabled()
    await user.click(screen.getByText('Check original request'))
    expect(client.getReleaseRequest).toHaveBeenCalledWith('default', original.requestId)
    vi.mocked(client.getRelease).mockRejectedValue(new AdminAPIError({ code: 'forbidden', status: 403, message: 'PRIVATE' }))
    await user.click(screen.getByText('Refresh release'))
    expect(client.getRelease).toHaveBeenCalledWith('recovered')
    expect(screen.getByRole('alert')).toHaveTextContent('Request permission')
    expect(document.body).not.toHaveTextContent(/PRIVATE|recovered|base-1/)
  })

  it('offers both tabs and can render the history tab from an injected client', async () => {
    const user = userEvent.setup()
    render(<PublishPanel {...props} client={clientStub()} />)
    expect(screen.getByTestId('publish-tab-drafts')).toHaveAttribute('aria-selected', 'true')
    expect(screen.getByTestId('publish-button')).toBeInTheDocument()
    await user.click(screen.getByTestId('publish-tab-history'))
    expect(await screen.findByTestId('release-history')).toBeInTheDocument()
    expect(screen.queryByTestId('publish-button')).not.toBeInTheDocument()
  })

  it('shows the two post-convergence verification actions', async () => {
    const user = userEvent.setup()
    const onOpenView = vi.fn()
    render(<PublishPanel {...props} onOpenView={onOpenView} />)
    expect(screen.getByTestId('post-publish-actions')).toBeInTheDocument()
    await user.click(screen.getByTestId('go-models-hub'))
    await user.click(screen.getByTestId('go-playground'))
    expect(onOpenView).toHaveBeenNthCalledWith(1, 'models')
    expect(onOpenView).toHaveBeenNthCalledWith(2, 'explain')
  })
})
