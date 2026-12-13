import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { SchemaConfigEditor } from './components/SchemaConfigEditor'

describe('SchemaConfigEditor', () => {
  it('renders enum fields from config schema', async () => {
    const user = userEvent.setup()
    const onChange = vi.fn()
    render(
      <SchemaConfigEditor
        schema={{
          type: 'object',
          properties: {
            mode: { type: 'string', enum: ['fast', 'safe'] },
          },
        }}
        mount={{ active: 'weighted@builtin', config: { mode: 'fast' } }}
        onChange={onChange}
      />,
    )
    const select = screen.getByRole('combobox')
    await user.selectOptions(select, 'safe')
    expect(onChange).toHaveBeenCalledWith({
      active: 'weighted@builtin',
      config: { mode: 'safe' },
    })
  })
})