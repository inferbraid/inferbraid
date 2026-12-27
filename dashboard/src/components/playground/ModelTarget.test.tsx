import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import App from '../../App'
import { createAdminFixtureFetch, createDefaultFixtureState } from '../../api/fixture'

afterEach(() => {
  vi.unstubAllGlobals()
  vi.unstubAllEnvs()
})

async function open(model: string, duplicate = false) {
  const state = createDefaultFixtureState()
  const chat = state.entries['default/chat']
  Object.assign(chat.spec, { host: 'chat.example.test', pathPrefix: '/' })
  const route = state.routes['default/demo-model']
  function add(name: string, model: string, host: string, prefix: string) {
    state.entries['default/' + name] = {
      meta: { ...chat.meta, name }, spec: { ...chat.spec, host, pathPrefix: prefix },
    }
    state.routes['default/' + name] = {
      meta: { ...route.meta, name }, entryId: name,
      spec: { ...route.spec, model, operationId: 'openai.embeddings' },
    }
  }
  add('vector', 'vector', 'vector.example.test', '/embed')
  add('broken', 'broken', '*.example.test', '/bad')
  if (duplicate) {
    state.routes['default/vector'].spec.operationId = 'openai.chat'
    add('vector2', 'vector', 'second.example.test', '/two')
  }
  const send = vi.fn(async () => Response.json({ data: [] }))
  vi.stubGlobal('fetch', send)
  vi.stubEnv('VITE_DATA_BASE_URL', 'http://localhost:18080')
  window.history.replaceState(null, '', '#/models')
  render(<App useFixture fetchImpl={createAdminFixtureFetch(state)} />)
  fireEvent.change(screen.getByTestId('token-input'), { target: { value: 'test-token' } })
  fireEvent.click(screen.getByRole('button', { name: /sign in/i }))
  const buttons = await screen.findAllByTestId('try-in-playground-' + model)
  fireEvent.click(buttons[buttons.length - 1])
  await screen.findByTestId('field-data-url')
  return send
}

const field = (name: string) => screen.getByTestId('field-' + name)
function change(name: string, value: string) {
  fireEvent.change(field(name), { target: { value } })
}
const chat = 'http://chat.example.test:18080'
const vector = 'http://vector.example.test:18080/embed'

it.each([
  ['vector', 'demo-model', vector, chat, '/v1/chat/completions'],
  ['demo-model', 'vector', chat, vector, '/v1/embeddings'],
])('switches from %s to %s without sending or carrying the old key', async (start, next, before, after, path) => {
  const send = await open(start)
  expect(field('data-url')).toHaveValue(before)
  change('try-api-key', 'fake-before')
  change('try-model', next)
  expect(field('data-url')).toHaveValue(after)
  expect(field('try-path')).toHaveValue(path)
  expect(field('try-api-key')).toHaveValue('')
  expect(screen.getByTestId('curl-export')).toHaveTextContent(after + path)
  fireEvent.submit(screen.getByTestId('try-request-form'))
  expect(send).not.toHaveBeenCalled()
  change('try-api-key', 'fake-after')
  fireEvent.submit(screen.getByTestId('try-request-form'))
  await waitFor(() => expect(send).toHaveBeenCalledTimes(1))
  expect(send).toHaveBeenCalledWith(after + path, expect.objectContaining({
    headers: expect.objectContaining({ Authorization: 'Bearer fake-after' }),
  }))
})

it('keeps an explicit route for duplicate names and allows a visible manual override', async () => {
  const send = await open('vector', true)
  const second = 'http://second.example.test:18080/two'
  expect(field('data-url')).toHaveValue(second)
  change('try-model', 'demo-model')
  expect(field('data-url')).toHaveValue(chat)
  change('try-model', 'vector')
  expect(field('data-url')).toHaveValue(second)
  change('try-api-key', 'fake-key')
  change('data-url', 'https://manual.example.test/custom')
  expect(field('try-api-key')).toHaveValue('')
  change('try-model', 'demo-model')
  expect(field('data-url')).toHaveValue('https://manual.example.test/custom')
  expect(screen.getByText(/manual override/i)).toBeVisible()
  fireEvent.click(screen.getByRole('button', { name: /use automatic address/i }))
  expect(field('data-url')).toHaveValue(chat)
  expect(field('try-api-key')).toHaveValue('')
  expect(send).not.toHaveBeenCalled()
})

it.each(['broken', 'vector'])('blocks missing or ambiguous targets for %s', async model => {
  const send = await open('demo-model', true)
  change('try-api-key', 'fake-before')
  change('try-model', model)
  expect(field('data-url')).toHaveValue('')
  expect(screen.getByTestId('export-curl')).toBeDisabled()
  expect(screen.queryByTestId('curl-export')).toBeNull()
  expect(screen.getByRole('button', { name: /send request/i })).toBeDisabled()
  fireEvent.submit(screen.getByTestId('try-request-form'))
  expect(send).not.toHaveBeenCalled()
})

it('reopens the explicitly selected same-name route in the model directory', async () => {
  const send = await open('vector', true)
  fireEvent.click(screen.getByTestId('tab-models'))
  const code = await screen.findByTestId('connect-code')
  expect(code).toHaveTextContent('http://second.example.test:18080/two/v1/embeddings')
  expect(send).not.toHaveBeenCalled()
})
