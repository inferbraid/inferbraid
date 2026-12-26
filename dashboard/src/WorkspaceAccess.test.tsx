import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { expect, it } from 'vitest'
import App from './App'
import { createAdminFixtureFetch, createDefaultFixtureState, fixtureCapabilities } from './api/fixture'

it.each([
  ['denied', '请联系管理员'],
  ['unsupported', '请核对版本'],
  ['empty', '请先检查目录加载状态'],
  ['ready', ''],
])('explains setup availability without submitting requests (%s)', async (scenario, reason) => {
  const state = createDefaultFixtureState()
  const capabilities = fixtureCapabilities()
  if (scenario === 'denied') delete capabilities.features['diagnostics.probe']
  if (scenario === 'unsupported') capabilities.features['diagnostics.probe'].supported = false
  state.capabilities = capabilities
  const fixture = createAdminFixtureFetch(state)
  const writes: string[] = []
  render(<App useFixture fetchImpl={async (input, init) => {
    if (init?.method && init.method !== 'GET') writes.push(String(input))
    if (scenario === 'empty' && String(input).endsWith('/plugins')) return Response.json({ plugins: [] })
    return fixture(input, init)
  }} />)
  const input = screen.getByTestId('token-input')
  fireEvent.change(input, { target: { value: 'test-token' } })
  fireEvent.submit(input.closest('form')!)
  const button = await screen.findByTestId('header-quick-setup-wizard')
  fireEvent.click(screen.getByTestId('locale-zh-CN'))
  if (reason) {
    await waitFor(() => expect(button).toHaveAccessibleDescription(expect.stringContaining(reason)))
    expect(button).toBeDisabled()
    fireEvent.click(button)
    expect(screen.queryByTestId('quick-setup-wizard')).toBeNull()
  } else {
    await waitFor(() => expect(button).toBeEnabled())
    expect(button).not.toHaveAttribute('aria-describedby')
  }
  fireEvent.click(screen.getByTestId('locale-en'))
  expect(writes).toEqual([])
})
