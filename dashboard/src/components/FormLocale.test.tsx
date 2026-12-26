import { PluginMountSelector } from './common/PluginMountSelector'
import { ModelSyncDialog } from './pools/ModelSyncDialog'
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

it('explains mount gates without changing retained or required mounts', async () => {
  const user = userEvent.setup()
  const onChange = vi.fn()
  const plugin = (name: string) => ({
    name, key: name + '@builtin', version: 'v1', runtime: 'builtin', category: 'l1',
    stages: ['RequestAdmit'], publishable: true, schemaStatus: 'approved',
    sensitivePolicy: 'deny', configSchema: { type: 'object', properties: { size: { type: 'integer' } } },
  })
  const mounts = [{ active: 'old@builtin' }, { active: 'required@builtin' }]
  const catalog = [plugin('required'), plugin('new'), { ...plugin('pending'), schemaStatus: 'pending' },
    { ...plugin('unsafe'), sensitivePolicy: 'unknown' }]
  const view = (disabled: boolean) => <LocaleProvider><PluginMountSelector label="RequestAdmit"
    category="l1" stages={['RequestAdmit']} catalog={catalog} mounts={mounts} disabled={disabled} onChange={onChange} /></LocaleProvider>
  const { rerender } = render(view(true))
  expect(screen.getByText(/请检查编辑权限/)).toBeVisible()
  expect(screen.getByTestId('mount-new@builtin')).toBeDisabled()
  rerender(view(false))
  expect(screen.queryByText(/请检查编辑权限/)).toBeNull()
  for (const [name, reason] of [
    ['old', /当前目录未提供/], ['required', /无法移除已有的 RequestAdmit/],
    ['pending', /没有已审批/], ['unsafe', /敏感数据策略/],
  ] as const) {
    const control = screen.getByTestId('mount-' + name + '@builtin')
    expect(control).toHaveAccessibleName(reason)
    expect(control).toBeDisabled()
    await user.click(control)
  }
  expect(onChange).not.toHaveBeenCalled()
  expect(screen.getByTestId('mount-config-required@builtin')).toBeVisible()
  await user.click(screen.getByTestId('mount-new@builtin'))
  expect(onChange).toHaveBeenCalledWith([...mounts, { active: 'new@builtin' }])
})

it('rejects duplicate public names and submits the original model and scope values', async () => {
  const user = userEvent.setup()
  const sync = vi.fn().mockResolvedValue(undefined)
  render(<LocaleProvider><ModelSyncDialog namespace="Namespace" poolName="Pool" models={['Select', 'Publish']}
    entries={['Entry']} onSyncModels={sync} onClose={vi.fn()} /></LocaleProvider>)
  const name = screen.getByLabelText('Publish 的公开模型名')
  const submit = screen.getByRole('button', { name: '写入路由草稿' })
  fireEvent.change(name, { target: { value: 'Select' } })
  await user.click(submit)
  expect(screen.getByRole('alert')).toHaveTextContent('公开模型名不能重复')
  expect(sync).not.toHaveBeenCalled()
  fireEvent.change(name, { target: { value: 'Publish' } })
  await user.click(submit)
  expect(await screen.findByText(/路由草稿已写入/)).toBeVisible()
  expect(sync).toHaveBeenCalledWith(['Select', 'Publish'].map(routeKey => expect.objectContaining({
    namespace: 'Namespace', entryId: 'Entry', routeKey,
    spec: expect.objectContaining({ model: routeKey, operationId: 'openai.chat', targets: [{ pool: 'Pool', weight: 100 }] }),
  })))
})
