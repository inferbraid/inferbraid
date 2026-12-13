import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import App from './App'
import { createAdminFixtureFetch, createDefaultFixtureState } from './api/fixture'

async function setup() {
  const state = createDefaultFixtureState()
  const fixture = createAdminFixtureFetch(state)
  const requests: { method: string; path: string; body?: string }[] = []
  render(<App useFixture fixtureState={state} fetchImpl={async (input, init) => {
    const path = String(input)
    requests.push({ method: init?.method ?? 'GET', path, body: init?.body == null ? undefined : String(init.body) })
    return fixture(input, init)
  }} />)
  const user = userEvent.setup()
  await user.type(screen.getByTestId('token-input'), 'test-token')
  await user.click(screen.getByRole('button', { name: 'Sign in' }))
  await user.click(await screen.findByTestId('type-tab-pool'))
  return { user, state, requests }
}

describe('provider presets', () => {
  it('opens a prefilled pool editor from a preset and supports going back to reselect', async () => {
    const { user } = await setup()
    expect(screen.getByTestId('provider-presets')).toBeInTheDocument()
    await user.click(screen.getByTestId('provider-preset-openai'))
    const dialog = await screen.findByTestId('provider-preset-dialog')
    expect(within(dialog).getByTestId('editor-dialog-step')).toHaveTextContent('OpenAI')
    expect(within(dialog).getByTestId('field-preset-endpoint')).toHaveValue('https://api.openai.com')
    expect(within(dialog).getByTestId('field-preset-name')).toHaveValue('openai')
    expect(within(dialog).getByTestId('editor-dialog-back')).toHaveTextContent(/Reselect preset/)

    await user.click(within(dialog).getByTestId('editor-dialog-back'))
    expect(within(dialog).getByTestId('provider-preset-list')).toBeInTheDocument()
    expect(screen.getAllByRole('dialog')).toHaveLength(1)
    await user.click(within(dialog).getByTestId('provider-preset-vllm'))
    expect(within(dialog).getByTestId('field-preset-upstream-model')).toHaveValue('Qwen/Qwen3-8B')
    expect(within(dialog).getByTestId('add-preset-endpoint')).toBeInTheDocument()
  })

  it('saves a standard BackendPoolSpec draft without If-Match', async () => {
    const { user, state, requests } = await setup()
    await user.click(screen.getByTestId('provider-preset-deepseek'))
    const dialog = await screen.findByTestId('provider-preset-dialog')
    await user.clear(within(dialog).getByTestId('field-preset-name'))
    await user.type(within(dialog).getByTestId('field-preset-name'), 'deepseek-prod')
    await user.click(within(dialog).getByRole('button', { name: 'Save draft' }))
    await waitFor(() => expect(screen.queryByTestId('provider-preset-dialog')).not.toBeInTheDocument())
    const write = requests.find((item) => item.method === 'PUT' && item.path.includes('/pools/deepseek-prod'))
    expect(write).toBeDefined()
    expect(JSON.parse(write!.body ?? '{}')).toMatchObject({
      kind: 'external',
      protocol: { active: 'openai-chat@builtin' },
      upstreamAuth: 'none',
      staticEndpoints: [{ address: 'https://api.deepseek.com', selectable: true }],
      l2Pipeline: {},
    })
    expect(state.pools['default/deepseek-prod'].spec.kind).toBe('external')
  })
})
