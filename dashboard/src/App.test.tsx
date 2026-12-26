import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it } from 'vitest'
import App from './App'
import { createAdminFixtureFetch, createDefaultFixtureState } from './api/fixture'
import { CRD_DELETE_WARNING } from './lib/sources'

beforeEach(() => {
  localStorage.clear()
  sessionStorage.clear()
})

async function signIn(user: ReturnType<typeof userEvent.setup>, token = 'test-token') {
  const input = screen.getByTestId('token-input')
  await user.clear(input)
  await user.type(input, token)
  await user.click(screen.getByRole('button', { name: /sign in/i }))
}

describe('Dashboard Admin flows', () => {
  it('rejects unauthorized sign-in', async () => {
    const user = userEvent.setup()
    render(<App useFixture />)
    await signIn(user, 'wrong-token')
    expect(await screen.findByTestId('auth-error')).toHaveTextContent(/not authorized|unauthorized/i)
  })

  it('filters by resource type tabs and can clear an empty name search', async () => {
    const user = userEvent.setup()
    render(<App useFixture />)
    await signIn(user)
    await user.click(await screen.findByTestId('type-tab-pool'))
    const search = screen.getByRole('searchbox')
    await user.type(search, 'DEFAULT/GPU')
    expect(screen.getByTestId('resource-row-pool-gpu-pool')).toBeInTheDocument()
    await user.clear(search)
    await user.type(search, 'missing-name')
    expect(screen.getByText('No matching resources')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Clear search' }))
    expect(screen.getByTestId('resource-row-pool-gpu-pool')).toBeInTheDocument()
    await user.click(screen.getByTestId('type-tab-entry'))
    expect(screen.getByTestId('resource-row-entry-chat')).toBeInTheDocument()
    expect(screen.queryByTestId('resource-row-pool-gpu-pool')).not.toBeInTheDocument()
  })

  it('shows sign-in progress and does not send duplicate requests', async () => {
    const user = userEvent.setup()
    const fixtureFetch = createAdminFixtureFetch(createDefaultFixtureState())
    let finish = () => {}
    const pending = new Promise<void>((resolve) => { finish = resolve })
    let statusRequests = 0
    render(<App useFixture fetchImpl={async (input, init) => {
      if (String(input).endsWith('/status')) {
        statusRequests++
        await pending
      }
      return fixtureFetch(input, init)
    }} />)
    try {
      await signIn(user)
      const progress = screen.getByRole('button', { name: 'Signing in…' })
      expect(progress).toBeDisabled()
      await user.click(progress)
      expect(statusRequests).toBe(1)
    } finally {
      finish()
    }
    await screen.findByTestId('overview')
  })

  it('explains that access logs require an entry observer', async () => {
    const user = userEvent.setup()
    render(<App useFixture />)
    await signIn(user)
    expect(await screen.findByText(/Only an Observer mounted on an Entry/i)).toHaveTextContent(
      /asynchronously.*no access log/i,
    )
    expect(screen.queryByText(/Each data-plane request is printed/i)).not.toBeInTheDocument()
  })

  it('can refresh the inventory without starting a new session', async () => {
    const user = userEvent.setup()
    const fixtureFetch = createAdminFixtureFetch(createDefaultFixtureState())
    let snapshots = 0
    render(<App useFixture fetchImpl={async (input, init) => {
      if (String(input).endsWith('/snapshot') && ++snapshots === 1) {
        return Response.json({ version: 'test', resources: {} })
      }
      return fixtureFetch(input, init)
    }} />)
    await signIn(user)
    await user.click(await screen.findByTestId('type-tab-route'))
    expect(await screen.findByText(/No model routes yet/i)).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Refresh' }))
    await user.click(await screen.findByTestId('type-tab-entry'))
    expect(await screen.findByTestId('resource-row-entry-chat')).toBeInTheDocument()
  })

  it('returns to an empty sign-in form and clears the previous workspace after sign-out', async () => {
    const user = userEvent.setup()
    render(<App useFixture />)
    await signIn(user)
    await user.click(await screen.findByTestId('tab-explain'))
    await user.click(screen.getByRole('button', { name: 'Sign out' }))
    expect(screen.getByTestId('token-input')).toHaveValue('')
    expect(screen.queryByTestId('explain-panel')).not.toBeInTheDocument()
    await signIn(user)
    expect(await screen.findByTestId('tab-resources')).toHaveAttribute('aria-current', 'page')
  })

  it('validates entry form fields before save', async () => {
    const user = userEvent.setup()
    render(<App useFixture />)
    await signIn(user)
    await user.click(await screen.findByTestId('type-tab-entry'))
    const open = await screen.findByTestId('edit-entry-chat')
    open.focus()
    await user.keyboard('{Enter}')
    const host = await screen.findByTestId('field-host')
    await user.clear(host)
    await user.click(screen.getByRole('button', { name: /save draft/i }))
    expect(await screen.findByTestId('validation-error')).toHaveTextContent(/host/)
  })

  it('keeps draft input on revision conflict', async () => {
    const state = createDefaultFixtureState()
    const fixtureFetch = createAdminFixtureFetch(state)
    const fetchImpl: typeof fetch = async (input, init) => {
      const url = String(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url)
      if (url.includes('/entries/') && (init?.method ?? 'GET').toUpperCase() === 'PUT') {
        return new Response(
          JSON.stringify({
            code: 'precondition_mismatch',
            message: 'If-Match does not match',
            status: 412,
          }),
          { status: 412, headers: { 'Content-Type': 'application/json' } },
        )
      }
      return fixtureFetch(input, init)
    }
    const user = userEvent.setup()
    render(<App useFixture fixtureState={state} fetchImpl={fetchImpl} />)
    await signIn(user)
    await user.click(await screen.findByTestId('type-tab-entry'))
    await user.click(await screen.findByTestId('resource-row-entry-chat'))
    const host = await screen.findByTestId('field-host')
    await user.clear(host)
    await user.type(host, 'kept.example.com')
    await user.click(screen.getByRole('button', { name: /save draft/i }))
    expect(await screen.findByTestId('conflict-banner')).toHaveTextContent(/conflict/i)
    expect(host).toHaveValue('kept.example.com')
  })

  it('keeps GitOps-managed drafts read-only without exposing source details', async () => {
    const user = userEvent.setup()
    render(<App useFixture />)
    await signIn(user)
    await user.click(screen.getByTestId('tab-publish'))
    expect(await screen.findByTestId('publish-message')).toHaveTextContent('GitOps managed')
    expect(screen.getByRole('button', { name: 'Preview' })).toBeDisabled()
    expect(screen.getByTestId('publish-button')).toBeDisabled()
    expect(document.body).not.toHaveTextContent('uid-abc')
  })

  it('reports pending convergence without exposing individual members', async () => {
    const user = userEvent.setup()
    const fixture = createDefaultFixtureState()
    fixture.pools['default/gpu-pool'].meta.source = { kind: 'api' }
    render(<App useFixture fixtureState={fixture} />)
    await signIn(user)
    await user.click(screen.getByTestId('tab-publish'))
    await user.click(screen.getByRole('button', { name: 'Preview' }))
    await user.click(screen.getByTestId('publish-button'))
    expect(await screen.findByTestId('publish-message')).toHaveTextContent(/convergence not confirmed/i)
    expect(screen.queryByTestId('member-summary')).not.toBeInTheDocument()
    expect(screen.getByTestId('publish-panel')).not.toHaveTextContent('sg-1')
  })

  it('writes credentials without echoing material and without storage persistence', async () => {
    const user = userEvent.setup()
    render(<App useFixture />)
    await signIn(user)
    await user.click(await screen.findByTestId('type-tab-credential'))
    await user.click(await screen.findByTestId('resource-row-credential-upstream-key'))
    const material = await screen.findByTestId('credential-material')
    await user.type(material, 'plain-secret-value')
    await user.click(screen.getByRole('button', { name: /write credential version/i }))
    expect(await screen.findByTestId('credential-cleared')).toBeInTheDocument()
    expect(material).toHaveValue('')
    expect(screen.getAllByTestId('masked-meta')[0]).toHaveTextContent('[redacted]')
    expect(localStorage.length).toBe(0)
    expect(sessionStorage.length).toBe(0)
  })

  it('clears credential material after a successful write even if the inventory refresh fails', async () => {
    const user = userEvent.setup()
    const fixtureFetch = createAdminFixtureFetch(createDefaultFixtureState())
    let written = false
    render(<App useFixture fetchImpl={async (input, init) => {
      const path = String(input)
      if (written && path.endsWith('/snapshot')) {
        return Response.json({ message: 'Snapshot unavailable' }, { status: 503 })
      }
      const response = await fixtureFetch(input, init)
      if (path.includes('/credentials/') && init?.method === 'PUT' && response.ok) written = true
      return response
    }} />)
    await signIn(user)
    await user.click(await screen.findByTestId('type-tab-credential'))
    await user.click(await screen.findByTestId('edit-credential-upstream-key'))
    const material = await screen.findByTestId('credential-material')
    await user.type(material, 'fake-key')
    await user.click(screen.getByRole('button', { name: /write credential version/i }))
    expect(await screen.findByTestId('credential-cleared')).toBeInTheDocument()
    expect(material).toHaveValue('')
    expect(screen.getByText('Change saved, but inventory refresh failed.')).toBeInTheDocument()
  })

  it('shows CRD re-reconcile warning on delete', async () => {
    const user = userEvent.setup()
    render(<App useFixture />)
    await signIn(user)
    await user.click(await screen.findByTestId('type-tab-pool'))
    await user.click(await screen.findByTestId('delete-pool-gpu-pool'))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByTestId('crd-reconcile-warning')).toHaveTextContent(CRD_DELETE_WARNING)
    await user.click(within(dialog).getByRole('button', { name: 'Cancel' }))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Delete default/gpu-pool' })).toHaveFocus()
  })

  it('stubs Explain until I-03', async () => {
    const user = userEvent.setup()
    render(<App useFixture />)
    await signIn(user)
    await user.click(screen.getByTestId('tab-explain'))
    await user.click(screen.getByRole('button', { name: /run explain/i }))
    await waitFor(() => {
      expect(screen.getByTestId('explain-result')).toHaveTextContent(/stub/i)
    })
  })
})
