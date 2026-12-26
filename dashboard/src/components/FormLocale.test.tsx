import { fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import type { AdminClient } from '../api/client'
import { LocaleProvider, LOCALE_STORAGE_KEY, useI18n } from '../i18n'
import { PublishPanel } from './PublishPanel'
import { SchemaConfigEditor } from './SchemaConfigEditor'

beforeEach(() => localStorage.setItem(LOCALE_STORAGE_KEY, 'zh-CN'))
afterEach(() => localStorage.removeItem(LOCALE_STORAGE_KEY))

function English() {
  const { setLocale } = useI18n()
  return <button onClick={() => setLocale('en')}>English</button>
}

it('keeps invalid JSON across language changes and never submits it', async () => {
  const user = userEvent.setup()
  const change = vi.fn()
  const schema = { type: 'object', properties: { Publish: { type: 'string' } } }
  render(<LocaleProvider><English /><SchemaConfigEditor schema={schema} mount={{ active: 'test@builtin' }} onChange={change} /></LocaleProvider>)
  expect(screen.getByText('Publish')).toBeVisible()
  screen.getByRole('tab', { name: 'JSON' }).focus()
  await user.keyboard('{Enter}')
  const editor = screen.getByLabelText('配置（JSON）')
  fireEvent.change(editor, { target: { value: '{broken' } })
  expect(screen.getByRole('alert')).toHaveTextContent('JSON 无效')
  expect(screen.getByRole('tab', { name: '表单' })).toBeDisabled()
  await user.click(screen.getByText('English'))
  expect(screen.getByRole('tab', { name: 'Form' })).toBeDisabled()
  expect(editor).toHaveValue('{broken')
  expect(change).not.toHaveBeenCalled()
})

it('requires explicit scope and keeps preview-only requests unpublished', async () => {
  const user = userEvent.setup()
  const publish = vi.fn()
  const preview = vi.fn().mockResolvedValue({ previewRef: 'p' })
  const client = { getReleaseRequest: vi.fn() } as unknown as AdminClient
  const releaseGroups = ['Publish', 'Preview'].map(releaseGroup => ({ releaseGroup, desiredRevision: 'r1' }))
  const selection = { namespace: 'Entry', kind: 'entry', name: 'Release', revision: 'r2' }
  render(<LocaleProvider><PublishPanel client={client} status={{ releaseGroups }} publishAllowed={false}
    buildSelections={() => [selection]} onPreview={preview} onPublish={publish} onRefreshRelease={vi.fn()} /></LocaleProvider>)
  const button = screen.getByRole('button', { name: '预览' })
  expect(button).toBeDisabled()
  await user.selectOptions(screen.getByRole('combobox'), 'Publish')
  await user.click(button)
  expect(preview).toHaveBeenCalledWith(expect.objectContaining({ releaseGroup: 'Publish', selections: [selection] }))
  expect(await screen.findByText(/仅可预览/)).toBeVisible()
  const submit = screen.getByRole('button', { name: '发布' })
  expect(submit).toBeDisabled()
  await user.click(submit)
  expect(publish).not.toHaveBeenCalled()
})
