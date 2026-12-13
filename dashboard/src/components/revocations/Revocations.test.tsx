import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { RevocationsPage } from '../../pages/RevocationsPage'
import type { AdminClient } from '../../api/client'
import type { Status } from '../../api/types'

const status: Status = {
  releaseGroups: [{ releaseGroup: 'default', desiredRevision: 'base-1', converged: true }],
}

function clientStub(): AdminClient {
  return {
    listRevocations: vi.fn().mockResolvedValue({
      releaseGroup: 'default',
      watermark: 3,
      records: [
        {
          versionId: 'default/upstream-key@v1', kind: 'credential', cancelInFlight: true,
          watermark: 3, revokedAt: '2026-12-12T10:00:00Z',
        },
      ],
    }),
    createRevocation: vi.fn().mockResolvedValue({ id: 'rev-4', watermark: '4' }),
  } as unknown as AdminClient
}

describe('Revocations page', () => {
  it('shows the watermark and all table fields, using - when the backend has no reason / createdBy', async () => {
    const client = clientStub()
    render(<RevocationsPage client={client} status={status} />)
    const row = await screen.findByTestId('revocation-row-3')
    expect(screen.getByTestId('revocation-watermark')).toHaveTextContent('3')
    expect(within(row).getByText('credential')).toBeInTheDocument()
    expect(row).toHaveTextContent('default/upstream-key@v1')
    expect(row).toHaveTextContent('Yes')
    expect(row).toHaveTextContent('2026')
    expect(within(row).getAllByText('-')).toHaveLength(3)
    expect(screen.queryByText(/plain-secret/)).not.toBeInTheDocument()
  })

  it('renders the enriched createdAt / createdBy / reason fields from the v1 backend contract', async () => {
    const client = clientStub()
    vi.mocked(client.listRevocations).mockResolvedValue({
      releaseGroup: 'default',
      watermark: 3,
      records: [{
        versionId: 'default/upstream-key@v1', kind: 'credential', cancelInFlight: true,
        watermark: 3, revokedAt: '2026-12-12T10:00:00Z', createdAt: '2026-12-12T10:00:00Z',
        createdBy: 'operator', reason: 'key rotated',
      }],
    })
    render(<RevocationsPage client={client} status={status} />)
    const row = await screen.findByTestId('revocation-row-3')
    expect(within(row).getByText('operator')).toBeInTheDocument()
    expect(within(row).getByText('key rotated')).toBeInTheDocument()
    expect(within(row).queryAllByText('-')).toHaveLength(0)
    expect(screen.getByText(/authorized session subject/)).toBeInTheDocument()
    expect(screen.queryByText(/plain-secret/)).not.toBeInTheDocument()
  })

  it('creates a revocation from the version dropdown with a reason via the danger EditorDialog', async () => {
    const user = userEvent.setup()
    const client = clientStub()
    render(
      <RevocationsPage
        client={client}
        status={status}
        versionOptions={['default/upstream-key@v1', 'default/plugin@v2']}
      />,
    )
    await screen.findByTestId('revocation-row-3')
    await user.click(screen.getByTestId('open-revocation-dialog'))
    const dialog = screen.getByTestId('revocation-editor')
    expect(dialog).toHaveTextContent('cannot be undone by publish rollback')
    expect(within(dialog).getByRole('button', { name: 'Revoke' })).toHaveClass('btn-danger')
    await user.selectOptions(screen.getByTestId('field-revocation-version-id'), 'default/plugin@v2')
    await user.selectOptions(screen.getByTestId('field-revocation-kind'), 'plugin')
    await user.type(screen.getByTestId('field-revocation-reason'), 'key leaked')
    await user.click(screen.getByTestId('field-revocation-cancel'))
    await user.click(within(dialog).getByRole('button', { name: 'Revoke' }))
    await waitFor(() => expect(client.createRevocation).toHaveBeenCalled())
    expect(client.createRevocation).toHaveBeenCalledWith(expect.objectContaining({
      releaseGroup: 'default',
      kind: 'plugin',
      versionId: 'default/plugin@v2',
      cancelInFlight: true,
      reason: 'key leaked',
      requestId: expect.any(String),
    }))
    expect(screen.queryByTestId('revocation-editor')).not.toBeInTheDocument()
  })

  it('supports the credential inline entry and an initial version id', async () => {
    const user = userEvent.setup()
    const client = clientStub()
    const onCreateFromCredential = vi.fn()
    render(
      <RevocationsPage
        client={client}
        status={status}
        versionOptions={['default/upstream-key@v1']}
        initialVersionId="default/upstream-key@v1"
        onCreateFromCredential={onCreateFromCredential}
      />,
    )
    expect(screen.getByTestId('credential-revocation-entry')).toBeInTheDocument()
    expect(screen.getByTestId('field-revocation-version-id')).toHaveValue('default/upstream-key@v1')
    await user.click(screen.getByTestId('inline-create-revocation'))
    expect(onCreateFromCredential).toHaveBeenCalledWith('default/upstream-key@v1')
    expect(screen.getByTestId('revocation-editor')).toBeInTheDocument()
  })
})
