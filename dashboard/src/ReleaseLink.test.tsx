import { fireEvent, render, screen, within } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { AdminClient } from './api/client'
import { ReleaseDetail } from './components/releases/ReleaseLink'

function client() {
  const api = new AdminClient({})
  vi.spyOn(api, 'getRelease').mockImplementation(async id => ({
    id, releaseGroup: 'g', candidateRevision: id + '-target', state: 'Committed',
    requestId: id, baseRevision: '', planDigest: 'digest',
  }))
  vi.spyOn(api, 'getStatus').mockResolvedValue({
    releaseGroups: [{ releaseGroup: 'g', desiredRevision: 'R2-target' }],
    committedRevision: 'R2-target', applied: true, appliedRevision: 'R1-target',
  })
  return api
}

it('keeps two release views independent and clears evidence on denial', async () => {
  const api = client()
  const first = render(<ReleaseDetail client={api} id="R1" group="g" onSignOut={vi.fn()} />)
  const second = render(<ReleaseDetail client={api} id="R2" group="g" onSignOut={vi.fn()} />)
  expect(await within(first.container).findAllByText('R1-target')).toHaveLength(2)
  expect(await within(second.container).findAllByText('R2-target')).toHaveLength(2)
  vi.mocked(api.getRelease).mockRejectedValueOnce(Error('private session'))
  fireEvent.click(within(first.container).getByText('Refresh'))
  await within(first.container).findByRole('alert')
  expect(first.container.textContent).not.toMatch(/private|target/)
  expect(second.container.textContent).toContain('R2-target')
})

it('discards late results and never infers local application from convergence', async () => {
  const api = client()
  let resolve!: (value: Awaited<ReturnType<AdminClient["getStatus"]>>) => void
  const delayed = new Promise<Awaited<ReturnType<AdminClient["getStatus"]>>>(done => { resolve = done })
  vi.mocked(api.getStatus).mockReturnValueOnce(delayed).mockResolvedValueOnce({ converged: true })
  const props = { client: api, group: 'g', onSignOut: vi.fn() }
  const view = render(<ReleaseDetail {...props} id="R1" />)
  view.rerender(<ReleaseDetail {...props} id="R2" />)
  await screen.findByText('R2-target')
  resolve(await api.getStatus())
  expect(await screen.findAllByText('Unknown')).toHaveLength(2)
  expect(view.container.textContent).not.toContain('R1-target')
})
