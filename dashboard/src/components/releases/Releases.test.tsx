import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { ReleaseHistoryTab } from './ReleaseHistoryTab'
import { PublishPanel } from '../PublishPanel'
import { AdminAPIError, type AdminClient } from '../../api/client'
import type { PreviewResponse, Release, ReleaseHistoryItem, ResourceSelection, Status } from '../../api/types'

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

const preview: PreviewResponse = { plan: { revision: 'cand-rollback' }, issues: null, diff: { summary: 'rollback' } }

function clientStub(overrides: Record<string, unknown> = {}): AdminClient {
  return {
    listReleaseHistory: vi.fn().mockResolvedValue({ releaseGroup: 'default', items }),
    previewRelease: vi.fn().mockResolvedValue(preview),
    createRelease: vi.fn().mockResolvedValue({ id: 'rel-rollback', state: 'Warming' }),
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
      releaseGroup: 'default', baseRevision: 'base-1', selections,
    }))
    expect(screen.getByTestId('rollback-preview-rel-1')).toBeInTheDocument()
    expect(client.createRelease).not.toHaveBeenCalled()
    await user.click(screen.getByTestId('publish-rollback-rel-1'))
    await waitFor(() => expect(client.createRelease).toHaveBeenCalled())
    expect(client.createRelease).toHaveBeenCalledWith({
      requestId: expect.any(String), releaseGroup: 'default', baseRevision: 'base-1', selections,
    })
    expect(await screen.findByTestId('rollback-published-rel-1')).toHaveTextContent('rel-rollback')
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
