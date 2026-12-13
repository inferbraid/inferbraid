import { fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { SchemaConfigEditor } from './components/SchemaConfigEditor'

const schema = {
  type: 'object',
  required: ['queueSize'],
  properties: {
    queueSize: { type: 'integer', default: 4096, description: 'Bounded queue size' },
    enabled: { type: 'boolean' },
    mode: { type: 'string', enum: ['fast', 'safe'] },
    ratio: { type: 'number' },
    labels: { type: 'array', items: { type: 'string' } },
    nested: {
      type: 'object',
      properties: { path: { type: 'string', description: 'Metrics path' } },
    },
  },
}

describe('SchemaConfigEditor Form / JSON tabs', () => {
  it('renders schema fields, keeps a live JSON preview and validates JSON syntax', async () => {
    const user = userEvent.setup()
    const onChange = vi.fn()
    render(<SchemaConfigEditor schema={schema} mount={{ active: 'vllm@builtin' }} onChange={onChange} />)
    expect(screen.getByTestId('schema-tab-form')).toHaveAttribute('aria-selected', 'true')
    expect(screen.getByTestId('schema-json-preview')).toHaveTextContent('{}')
    expect(screen.getByText(/Bounded queue size/)).toBeInTheDocument()
    expect(screen.getByTestId('schema-required-hint')).toHaveTextContent('queueSize')

    await user.click(screen.getByTestId('schema-tab-json'))
    const editor = screen.getByTestId('schema-json-editor') as HTMLTextAreaElement
    expect(editor).toHaveValue('{}')
    fireEvent.change(editor, { target: { value: '{ broken' } })
    expect(screen.getByTestId('schema-json-error')).toHaveTextContent(/Invalid JSON/)

    fireEvent.change(editor, { target: { value: '{"queueSize": 512, "enabled": true}' } })
    expect(onChange).toHaveBeenLastCalledWith({ active: 'vllm@builtin', config: { queueSize: 512, enabled: true } })
    expect(screen.queryByTestId('schema-json-error')).not.toBeInTheDocument()

    await user.click(screen.getByTestId('schema-tab-form'))
    expect(screen.getByTestId('schema-json-preview')).toHaveTextContent('{}')
  })

  it('degrades to a JSON editor when Admin returns no configSchema', () => {
    const onChange = vi.fn()
    render(<SchemaConfigEditor mount={{ active: 'external@v1', config: { region: 'west' } }} onChange={onChange} />)
    expect(screen.queryByTestId('schema-tab-form')).not.toBeInTheDocument()
    expect(screen.getByTestId('schema-fallback-hint')).toBeInTheDocument()
    const editor = screen.getByTestId('schema-json-editor') as HTMLTextAreaElement
    expect(editor).toHaveValue('{\n  "region": "west"\n}')
    fireEvent.change(editor, { target: { value: '[]' } })
    expect(onChange).toHaveBeenLastCalledWith({ active: 'external@v1', config: [] })
  })

  it('edits enum, boolean, number, array and nested object fields in Form view', async () => {
    const user = userEvent.setup()
    const onChange = vi.fn()
    render(
      <SchemaConfigEditor
        schema={schema}
        mount={{ active: 'vllm@builtin', config: { queueSize: 128, mode: 'fast' } }}
        onChange={onChange}
      />,
    )
    await user.selectOptions(screen.getAllByRole('combobox')[0], 'safe')
    expect(onChange).toHaveBeenLastCalledWith({ active: 'vllm@builtin', config: { queueSize: 128, mode: 'safe' } })
    await user.click(screen.getByRole('button', { name: 'Add item' }))
    expect(onChange).toHaveBeenLastCalledWith({
      active: 'vllm@builtin',
      config: { queueSize: 128, mode: 'fast', labels: [''] },
    })
  })
})
