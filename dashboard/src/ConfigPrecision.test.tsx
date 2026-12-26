import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { AdminClient } from './api/client'
import { RouteForm } from './components/RouteForm'
import { SchemaConfigEditor } from './components/SchemaConfigEditor'
import { ConfigPrecisionError, parseConfigJson } from './lib/configJson'
import { readResourceDraft } from './lib/createResource'

const config = '{"counter":9007199254740993,"nested":[-9007199254740995,18446744073709551615,0.1234567890123456789,1e400],"label":"9007199254740993","safe":9007199254740991}'
const mount = `{"active":"picker@v2","config":${config}}`
const pipeline = `{"filter":[{"active":"first@v1"},${mount}],"select":[${mount}]}`

function clientFor(spec: string) {
  const writes: string[] = []
  const client = new AdminClient({
    fetchImpl: async (_input, init) => {
      if (init?.method === 'PUT') writes.push(String(init.body))
      return new Response(`{"meta":{"name":"demo","namespace":"default","revision":"rev-1","source":{"kind":"admin"}},"entryId":"chat","spec":${writes.at(-1) ?? spec}}`)
    },
  })
  return { client, writes }
}

describe('exact plugin configuration numbers', () => {
  it('retains ordered raw tokens on direct submit and an unrelated edit after the PUT response', async () => {
    const { client, writes } = clientFor(`{"model":"demo","operationId":"openai.chat","targets":[{"pool":"backend","weight":100}],"l1Pipeline":${pipeline}}`)
    const route = await client.getRoute('default', 'chat', 'demo')
    render(<RouteForm route={route} onSave={(spec, revision) => client.putRoute('default', 'chat', 'demo', spec, revision)} />)
    fireEvent.submit(screen.getByTestId('route-form'))
    await screen.findByText(/draft saved/i)
    fireEvent.change(screen.getByTestId('field-route-model'), { target: { value: 'changed' } })
    fireEvent.submit(screen.getByTestId('route-form'))
    await waitFor(() => expect(writes).toHaveLength(2))
    expect(writes[1]).toContain('"model":"changed"')
    for (const body of writes) expect(body).toContain(pipeline)
  })

  it('preserves entry and pool mounts as numbers on the wire', async () => {
    const entry = clientFor(`{"primaryAuth":${mount},"observerPlugins":[${mount}]}`)
    const pool = clientFor(`{"metricsCollectors":[${mount}],"l2Pipeline":{"score":[${mount}]}}`)
    const { spec: entrySpec } = await entry.client.getEntry('default', 'chat')
    const { spec: poolSpec } = await pool.client.getPool('default', 'backend')
    await entry.client.putEntry('default', 'chat', { ...entrySpec, host: 'example.test' })
    await pool.client.putPool('default', 'backend', { ...poolSpec, upstreamModel: 'new' })
    for (const body of [...entry.writes, ...pool.writes]) expect(body.split(config)).toHaveLength(3)
  })

  it('preserves typed nested schema numbers, JSON edits, and the L2 hidden field', () => {
    const onChange = vi.fn()
    const schema = { type: 'object', properties: { nested: { type: 'object', properties: { counter: { type: 'integer' } } } } }
    render(<SchemaConfigEditor mount={{ active: 'test@v1' }} schema={schema} onChange={onChange} />)
    fireEvent.change(screen.getByLabelText('counter'), { target: { value: '9007199254740993' } })
    expect(JSON.stringify(onChange.mock.lastCall?.[0].config)).toBe('{"nested":{"counter":9007199254740993}}')
    fireEvent.click(screen.getByTestId('schema-tab-json'))
    fireEvent.change(screen.getByTestId('schema-json-editor'), { target: { value: config } })
    const edited = onChange.mock.lastCall?.[0]
    expect(JSON.stringify(edited.config)).toBe(config)
    const fields = new FormData()
    fields.set('namespace', 'default')
    fields.set('name', 'backend')
    fields.set('endpoint', 'https://model.example.test')
    fields.set('upstreamModel', 'demo')
    fields.set('l2Pipeline', JSON.stringify({ score: [edited] }))
    expect(JSON.stringify(readResourceDraft('pool', fields))).toContain(config)
  })

  it('blocks unsafe reads and both submit paths without source support, leaving strings and safe numbers editable', async () => {
    const descriptor = Object.getOwnPropertyDescriptor(JSON, 'rawJSON')!
    Object.defineProperty(JSON, 'rawJSON', { value: undefined })
    try {
      const { client, writes } = clientFor(`{"l1Pipeline":${pipeline}}`)
      await expect(client.getRoute('default', 'chat', 'demo')).rejects.toThrow(ConfigPrecisionError)
      expect(writes).toHaveLength(0)
      const submit = vi.fn()
      render(<form onSubmit={(event) => { event.preventDefault(); submit() }}>
        <SchemaConfigEditor mount={{ active: 'test@v1' }} onChange={vi.fn()} />
        <button>Save</button>
      </form>)
      const button = screen.getByRole('button', { name: 'Save' })
      const editor = screen.getByTestId('schema-json-editor')
      fireEvent.change(editor, { target: { value: config } })
      expect(screen.getByRole('alert')).toHaveTextContent('Editing blocked')
      fireEvent.click(button)
      fireEvent.submit(button.closest('form')!)
      expect(submit).not.toHaveBeenCalled()
      const safe = '{"value":9007199254740991,"quoted":"9007199254740993","ratio":0.5}'
      expect(parseConfigJson(safe)).toEqual(JSON.parse(safe))
      fireEvent.change(editor, { target: { value: safe } })
      fireEvent.click(button)
      expect(submit).toHaveBeenCalledOnce()
    } finally {
      Object.defineProperty(JSON, 'rawJSON', descriptor)
    }
  })
})
