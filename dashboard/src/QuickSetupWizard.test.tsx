import { act, fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import App from './App'
import { LocaleProvider, LOCALE_STORAGE_KEY } from './i18n'
import { AdminAPIError, type AdminClient } from './api/client'
import type { BuiltinPluginInfo, ListedResource, ProbeUpstreamResponse } from './api/types'
import { QuickSetupWizard } from './components/wizard/QuickSetupWizard'
import type { NewResource } from './lib/createResource'
import { assertNoSecretPersistence } from './lib/secrets'

function row(kind: ListedResource['kind'], name: string, summary = ''): ListedResource {
  return {
    kind,
    meta: { namespace: 'default', name, revision: `rev-${name}`, source: { kind: 'api' } },
    summary,
  }
}

const resources: ListedResource[] = [
  row('credential', 'upstream-key'),
  row('entry', 'chat', ''),
  row('route', 'demo-model', 'entry=chat'),
]

const catalog: BuiltinPluginInfo[] = [
  { name: 'healthy', version: 'builtin', category: 'l2', runtime: 'builtin', key: 'healthy@builtin', stages: ['Filter'], publishable: true },
  { name: 'least-request', version: 'builtin', category: 'l2', runtime: 'builtin', key: 'least-request@builtin', stages: ['Score'], publishable: true },
  { name: 'pick', version: 'builtin', category: 'l2', runtime: 'builtin', key: 'pick@builtin', stages: ['Pick'], publishable: true },
  { name: 'vllm-metrics', version: 'builtin', category: 'metrics_collector', runtime: 'builtin', key: 'vllm-metrics@builtin', stages: ['CollectSignals'], publishable: true },
  // Registered-only entries must never become selectable mounts.
  { name: 'least-latency', version: 'builtin', category: 'l2', runtime: 'builtin', key: 'least-latency@builtin', stages: ['Score'], publishable: false, state: 'registered' },
  { name: 'gpu-usage', version: 'builtin', category: 'metrics_collector', runtime: 'builtin', key: 'gpu-usage@builtin', stages: ['CollectSignals'], publishable: false, state: 'registered' },
]

const successfulProbe: ProbeUpstreamResponse = {
  ok: true, probeOrigin: 'control-plane', statusCode: 200, latencyMs: 42,
  models: ['gpt-4o', 'gpt-4o-mini'], modelCount: 2,
}

function renderWizard(probeResult: ProbeUpstreamResponse = successfulProbe) {
  const onCreate = vi.fn(async (_resource: NewResource) => {})
  const onClose = vi.fn()
  const onGoPublish = vi.fn()
  const onUnpublished = vi.fn()
  const onRefreshInventory = vi.fn(async () => {})
  const getRoute = vi.fn(async (_namespace: string, _entryId: string, name: string) => {
    if (name !== 'demo-model') throw new AdminAPIError({ status: 404, code: 'not_found', message: 'Missing' })
    return {
      meta: { namespace: 'default', name, revision: 'rev-live', source: { kind: 'api' } },
      entryId: 'chat',
      spec: { model: name, operationId: 'openai.chat', targets: [{ pool: 'old', weight: 100 }], l1Pipeline: {} },
    }
  })
  const putRoute = vi.fn(async () => ({}))
  const probeUpstream = vi.fn(async () => probeResult)
  const client = { probeUpstream, getRoute, putRoute } as unknown as AdminClient
  render(
    <LocaleProvider><QuickSetupWizard
      resources={resources}
      groups={['default', 'local']}
      builtinPlugins={catalog}
      client={client}
      onCreate={onCreate}
      onUnpublished={onUnpublished}
      onRefreshInventory={onRefreshInventory}
      onClose={onClose}
      onGoPublish={onGoPublish}
    /></LocaleProvider>,
  )
  return { onCreate, onClose, onGoPublish, onUnpublished, onRefreshInventory, probeUpstream, getRoute, putRoute }
}

async function externalToConfirm(user: ReturnType<typeof userEvent.setup>) {
  await user.click(screen.getByTestId('wizard-path-external'))
  await user.click(screen.getByRole('button', { name: 'Continue' }))
  await user.click(screen.getByTestId('wizard-run-probe'))
  await screen.findByTestId('wizard-probe-result')
  await user.click(screen.getByRole('button', { name: 'Continue' }))
}

beforeEach(() => {
  localStorage.clear()
  sessionStorage.clear()
})

describe('Quick Setup Wizard (two onboarding paths)', () => {
  it('uses one EditorDialog, splits into two paths and supports sub-step back / reselect', async () => {
    const user = userEvent.setup()
    renderWizard()
    const dialog = screen.getByTestId('quick-setup-wizard')
    expect(dialog).toBeInTheDocument()
    expect(screen.getAllByRole('dialog')).toHaveLength(1)
    expect(dialog.querySelector('.editor-dialog-shell')).toBeTruthy()
    expect(dialog.querySelector('.editor-dialog-header')).toBeTruthy()
    expect(dialog.querySelector('.editor-dialog-body')).toBeTruthy()
    expect(dialog.querySelector('.editor-dialog-footer')).toBeTruthy()
    // Legacy App entry semantics stay intact.
    expect(screen.getByTestId('policy-wizard')).toBeInTheDocument()
    expect(screen.getByTestId('editor-dialog-step')).toHaveTextContent(/choose a path/i)
    expect(screen.getByTestId('wizard-path-external')).toHaveTextContent(/External API/)
    expect(screen.getByTestId('wizard-path-self_hosted')).toHaveTextContent(/Self-hosted/)

    await user.click(screen.getByTestId('wizard-path-external'))
    expect(screen.getByTestId('wizard-base-url')).toHaveValue('https://api.openai.com')
    expect(screen.getByTestId('editor-dialog-back')).toHaveAccessibleName(/重选路线|Reselect path/)
    await user.click(screen.getByTestId('editor-dialog-back'))
    expect(screen.getByTestId('wizard-path-external')).toBeInTheDocument()

    await user.click(screen.getByTestId('wizard-path-self_hosted'))
    expect(screen.getByTestId('wizard-upstream-model')).toHaveValue('Qwen/Qwen3-8B')
    await user.click(screen.getByRole('button', { name: 'Continue' }))
    expect(screen.getByTestId('editor-dialog-step')).toHaveTextContent(/L2 \/ Metrics/)
    await user.click(screen.getByTestId('editor-dialog-back'))
    expect(screen.getByTestId('wizard-upstream-model')).toBeInTheDocument()
    await user.click(screen.getByTestId('wizard-reselect-path'))
    expect(screen.getByTestId('wizard-path-external')).toBeInTheDocument()
    expect(screen.getAllByRole('dialog')).toHaveLength(1)
  })

  it('uses a saved credential and binds a single renamed model without retaining the original route', async () => {
    const user = userEvent.setup()
    const w = renderWizard()
    await user.click(screen.getByTestId('wizard-path-external'))
    await user.selectOptions(screen.getByTestId('wizard-credential-mode'), 'existing')
    await user.selectOptions(screen.getByTestId('wizard-credential-select'), 'upstream-key')
    await user.click(screen.getByRole('button', { name: 'Continue' }))
    await user.click(screen.getByTestId('wizard-run-probe'))
    const result = await screen.findByTestId('wizard-probe-result')
    expect(result).toHaveTextContent('probeOrigin: control-plane')
    expect(result).toHaveTextContent('OK')
    expect(result).toHaveTextContent('200')
    expect(result).toHaveTextContent('42 ms')
    expect(result).toHaveTextContent('2 models')
    expect(w.probeUpstream).toHaveBeenCalledWith('default', {
      kind: 'external', endpoint: 'https://api.openai.com',
      credentialRef: 'upstream-key', upstreamAuth: 'credential', probePath: '/v1/models',
    })
    await user.click(screen.getByRole('button', { name: 'Continue' }))
    expect(screen.getByTestId('wizard-model-mapping')).toBeInTheDocument()
    expect(screen.queryByTestId('wizard-model-name')).not.toBeInTheDocument()
    fireEvent.change(screen.getByTestId('wizard-sync-name-0'), { target: { value: 'public-gpt' } })
    await user.click(screen.getByRole('button', { name: 'Write drafts' }))
    expect(screen.getByRole('alert')).toHaveTextContent('select only one upstream model')
    expect(w.onCreate).not.toHaveBeenCalled()
    await user.click(screen.getByTestId('wizard-sync-model-1'))
    expect(screen.getByText(/All requests to this pool/)).toHaveTextContent('upstreamModel gpt-4o')
    await user.click(screen.getByRole('button', { name: 'Write drafts' }))
    await screen.findByTestId('wizard-drafts-written')
    const drafts = w.onCreate.mock.calls.map(([draft]) => draft)
    expect(drafts).toMatchObject([
      { kind: 'pool', name: 'openai', spec: {
        kind: 'external', upstreamAuth: 'credential', credentialRef: 'upstream-key', upstreamModel: 'gpt-4o',
        staticEndpoints: [{ address: 'https://api.openai.com', selectable: true }], l2Pipeline: {},
      } },
      { kind: 'route', name: 'public-gpt', entryId: 'chat',
        spec: { model: 'public-gpt', targets: [{ pool: 'openai', weight: 100 }] } },
    ])
    expect(w.onUnpublished).toHaveBeenCalled()
    expect(w.onRefreshInventory).toHaveBeenCalled()
  })

  it('never probes an unsaved credential, including a name collision, and writes manual drafts in order', async () => {
    const user = userEvent.setup()
    const w = renderWizard()
    await user.click(screen.getByTestId('wizard-path-external'))
    await user.selectOptions(screen.getByTestId('wizard-credential-mode'), 'new')
    await user.type(screen.getByTestId('wizard-credential-material'), 'plain-secret-value')
    await user.click(screen.getByRole('button', { name: 'Continue' }))
    expect(screen.getByRole('alert')).toHaveTextContent('credential name is taken')
    fireEvent.change(screen.getByTestId('wizard-credential-name'), { target: { value: 'wizard-key' } })
    await user.click(screen.getByRole('button', { name: 'Continue' }))
    expect(screen.getByTestId('wizard-run-probe')).toBeDisabled()
    expect(screen.getByRole('status')).toHaveTextContent('Save the new credential and pool')
    await user.click(screen.getByTestId('wizard-run-probe'))
    await user.click(screen.getByRole('button', { name: 'Continue' }))
    expect(w.probeUpstream).not.toHaveBeenCalled()
    await user.selectOptions(screen.getByTestId('wizard-entry-select'), '__new_entry__')
    fireEvent.change(screen.getByTestId('wizard-entry-name'), { target: { value: 'chat-wizard' } })
    fireEvent.change(screen.getByTestId('wizard-model-name'), { target: { value: 'public-main' } })
    await user.click(screen.getByRole('button', { name: 'Write drafts' }))
    expect(await screen.findByTestId('wizard-drafts-written')).toHaveTextContent('Drafts written. Go to Releases to preview and publish.')
    expect(w.onCreate.mock.calls.map(([draft]) => draft)).toMatchObject([
      { kind: 'credential', name: 'wizard-key', write: { material: 'plain-secret-value' } },
      { kind: 'pool', name: 'openai', spec: { upstreamAuth: 'credential', credentialRef: 'wizard-key' } },
      { kind: 'entry', name: 'chat-wizard' },
      { kind: 'route', name: 'public-main', entryId: 'chat-wizard' },
    ])

    // Zero secret persistence / echo.
    expect(screen.queryByTestId('wizard-credential-material')).not.toBeInTheDocument()
    expect(screen.getByTestId('quick-setup-wizard')).not.toHaveTextContent('plain-secret-value')
    expect(localStorage.length).toBe(0)
    expect(sessionStorage.length).toBe(0)
    expect(() => assertNoSecretPersistence(localStorage)).not.toThrow()
    expect(() => assertNoSecretPersistence(sessionStorage)).not.toThrow()

    await user.click(screen.getByTestId('wizard-go-publish'))
    expect(w.onClose).toHaveBeenCalled()
    expect(w.onGoPublish).toHaveBeenCalled()
  })

  it('drops probe results and model selections on upstream changes, even when skipping the next probe', async () => {
    const user = userEvent.setup()
    const w = renderWizard()
    await externalToConfirm(user)
    await user.click(screen.getByTestId('wizard-sync-model-0'))
    await user.click(screen.getByTestId('editor-dialog-back'))
    await user.click(screen.getByTestId('editor-dialog-back'))
    fireEvent.change(screen.getByTestId('wizard-base-url'), { target: { value: 'https://other.example.test' } })
    await user.click(screen.getByRole('button', { name: 'Continue' }))
    expect(screen.queryByTestId('wizard-probe-result')).not.toBeInTheDocument()
    expect(screen.queryByTestId('wizard-probe-models')).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Continue' }))
    expect(screen.getByTestId('wizard-no-models')).toBeVisible()
    expect(screen.getByTestId('wizard-model-name')).toHaveValue('chat-model')
    await user.click(screen.getByRole('button', { name: 'Write drafts' }))
    await screen.findByTestId('wizard-drafts-written')
    expect(w.onCreate.mock.calls.map(([draft]) => draft)).toMatchObject([
      { kind: 'pool', spec: { staticEndpoints: [{ address: 'https://other.example.test' }] } },
      { kind: 'route', name: 'chat-model' },
    ])
  })

  it('ignores a late response after changing presets and forwards multiple selected models unchanged', async () => {
    const user = userEvent.setup()
    const w = renderWizard()
    let finish!: (result: ProbeUpstreamResponse) => void
    w.probeUpstream.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    await user.click(screen.getByTestId('wizard-path-external'))
    await user.click(screen.getByRole('button', { name: 'Continue' }))
    await user.click(screen.getByTestId('wizard-run-probe'))
    await user.click(screen.getByTestId('editor-dialog-back'))
    await user.selectOptions(screen.getByTestId('wizard-preset'), 'qwen')
    await user.click(screen.getByRole('button', { name: 'Continue' }))
    await user.click(screen.getByTestId('wizard-run-probe'))
    await screen.findByTestId('wizard-probe-result')
    await act(async () => finish({ ...successfulProbe, models: ['stale'] }))
    expect(screen.getByTestId('wizard-probe-models')).not.toHaveTextContent('stale')
    expect(w.probeUpstream).toHaveBeenLastCalledWith('default', expect.objectContaining({
      endpoint: 'https://dashscope.aliyuncs.com/compatible-mode/v1', probePath: '/compatible-mode/v1/models',
    }))
    await user.click(screen.getByRole('button', { name: 'Continue' }))
    await user.click(screen.getByRole('button', { name: 'Write drafts' }))
    await screen.findByTestId('wizard-drafts-written')
    const drafts = w.onCreate.mock.calls.map(([draft]) => draft)
    expect(drafts.map(item => item.name)).toEqual(['qwen', 'gpt-4o', 'gpt-4o-mini'])
    expect(drafts[0]).not.toHaveProperty('spec.upstreamModel')
  })

  it('distinguishes control-plane network unreachable from an upstream channel failure', async () => {
    const user = userEvent.setup()
    const w = renderWizard({
      ok: false, probeOrigin: 'control-plane', statusCode: 0, latencyMs: 98,
      errorCode: 'control_plane_network_unreachable', models: [], modelCount: 0,
      message: 'dial tcp: no route to host',
    })
    await user.click(screen.getByTestId('wizard-path-external'))
    await user.click(screen.getByRole('button', { name: 'Continue' }))
    await user.click(screen.getByTestId('wizard-run-probe'))
    expect(await screen.findByTestId('wizard-probe-result')).toHaveTextContent('Failed')
    expect(screen.getByTestId('wizard-probe-cp-unreachable')).toHaveTextContent(/Control-plane network unreachable/)
    expect(screen.getByTestId('wizard-probe-cp-unreachable')).toHaveTextContent(/Control-plane network unreachable/)
    expect(screen.getByTestId('wizard-probe-failed')).toHaveTextContent('control_plane_network_unreachable')
    await user.click(screen.getByRole('button', { name: 'Continue' }))
    expect(screen.getByTestId('wizard-no-models')).toBeInTheDocument()
    await user.selectOptions(screen.getByTestId('wizard-entry-select'), '__new_entry__')
    await user.clear(screen.getByTestId('wizard-model-name'))
    await user.type(screen.getByTestId('wizard-model-name'), 'offline-model')
    await user.click(screen.getByRole('button', { name: 'Write drafts' }))
    expect(await screen.findByTestId('wizard-drafts-written')).toBeInTheDocument()
    expect(w.onCreate.mock.calls.map(([draft]) => draft.kind)).toEqual(['pool', 'entry', 'route'])
  })

  it('uses PUT with If-Match on an existing route instead of a create', async () => {
    const user = userEvent.setup()
    const w = renderWizard({
      ok: true, probeOrigin: 'control-plane', statusCode: 200, latencyMs: 11,
      models: ['demo-model'], modelCount: 1,
    })
    await externalToConfirm(user)
    // Default existing entry "chat" and public model "demo-model" match the listed route row.
    expect(screen.getByTestId('wizard-entry-select')).toHaveValue('chat')
    expect(screen.getByTestId('wizard-sync-name-0')).toHaveValue('demo-model')
    await user.click(screen.getByRole('button', { name: 'Write drafts' }))
    expect(await screen.findByTestId('route-replacement-review')).toHaveTextContent('old (100) → openai (100)')
    expect(w.onCreate).not.toHaveBeenCalled()
    expect(w.putRoute).not.toHaveBeenCalled()
    await user.click(screen.getByRole('button', { name: 'Replace targets and write drafts' }))
    expect(await screen.findByTestId('wizard-drafts-written')).toBeInTheDocument()
    expect(w.getRoute).toHaveBeenCalledTimes(1)
    expect(w.getRoute).toHaveBeenCalledWith('default', 'chat', 'demo-model')
    expect(w.putRoute).toHaveBeenCalledWith('default', 'chat', 'demo-model',
      expect.objectContaining({ model: 'demo-model', targets: [{ pool: 'openai', weight: 100 }] }), 'rev-live')
    expect(w.onCreate.mock.calls.map(([draft]) => draft.kind)).toEqual(['pool'])
    expect(w.onUnpublished).toHaveBeenCalled()
  })

  it('writes a repeated upstream ID once and never syncs a deselected first model', async () => {
    const user = userEvent.setup()
    const w = renderWizard({ ...successfulProbe, models: ['first', 'next', 'next'] })
    await externalToConfirm(user)
    await user.click(screen.getByTestId('wizard-sync-model-0'))
    await user.click(screen.getByRole('button', { name: 'Write drafts' }))
    await screen.findByTestId('wizard-drafts-written')
    expect(w.onCreate.mock.calls.map(([draft]) => draft.name)).toEqual(['openai', 'next'])
  })

  it('stops before creating any draft when a listed route disappears during review', async () => {
    const user = userEvent.setup()
    const w = renderWizard({ ...successfulProbe, models: ['fresh', 'demo-model'] })
    w.getRoute.mockRejectedValue(new AdminAPIError({ status: 404, code: 'not_found', message: 'Missing' }))
    await externalToConfirm(user)
    await user.click(screen.getByRole('button', { name: 'Write drafts' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Cannot safely replace default/chat/demo-model')
    expect(w.putRoute).not.toHaveBeenCalled()
    expect(w.onCreate).not.toHaveBeenCalled()
  })

  it('self_hosted path recommends only publishable L2/Metrics plugins and writes drafts in order', async () => {
    const user = userEvent.setup()
    const w = renderWizard()
    await user.click(screen.getByTestId('wizard-path-self_hosted'))
    expect(screen.getByTestId('wizard-upstream-model')).toHaveValue('Qwen/Qwen3-8B')
    await user.click(screen.getByTestId('wizard-add-endpoint'))
    await user.type(screen.getByTestId('wizard-endpoint-address-1'), 'http://127.0.0.1:8001')
    await user.click(screen.getByTestId('wizard-endpoint-selectable-1'))
    await user.click(screen.getByRole('button', { name: 'Continue' }))

    expect(screen.getByTestId('wizard-metrics-vllm-metrics@builtin')).toBeChecked()
    expect(screen.getByTestId('wizard-l2-filter-healthy@builtin')).toBeChecked()
    expect(screen.getByTestId('wizard-l2-score-least-request@builtin')).toBeChecked()
    expect(screen.getByTestId('wizard-l2-pick-pick@builtin')).toBeChecked()
    expect(screen.queryByTestId('wizard-l2-score-least-latency@builtin')).not.toBeInTheDocument()
    expect(screen.queryByTestId('wizard-metrics-gpu-usage@builtin')).not.toBeInTheDocument()
    expect(screen.getByTestId('wizard-registered-only')).toHaveTextContent('least-latency@builtin')

    await user.click(screen.getByTestId('editor-dialog-back'))
    expect(screen.getByTestId('wizard-endpoint-address-1')).toHaveValue('http://127.0.0.1:8001')
    await user.click(screen.getByRole('button', { name: 'Continue' }))
    await user.click(screen.getByRole('button', { name: 'Continue' }))
    expect(screen.getByTestId('wizard-self-no-sync')).toBeInTheDocument()
    await user.selectOptions(screen.getByTestId('wizard-entry-select'), '__new_entry__')
    await user.clear(screen.getByTestId('wizard-entry-name'))
    await user.type(screen.getByTestId('wizard-entry-name'), 'self-entry')
    await user.clear(screen.getByTestId('wizard-model-name'))
    await user.type(screen.getByTestId('wizard-model-name'), 'my-public-model')
    await user.click(screen.getByRole('button', { name: 'Write drafts' }))

    expect(await screen.findByTestId('wizard-drafts-written')).toHaveTextContent('Drafts written. Go to Releases to preview and publish.')
    const drafts = w.onCreate.mock.calls.map(([draft]) => draft)
    expect(drafts.map((draft) => draft.kind)).toEqual(['pool', 'entry', 'route'])
    const pool = drafts[0]
    expect(pool.kind).toBe('pool')
    if (pool.kind !== 'pool') throw new Error('expected pool draft')
    expect(pool.spec).toMatchObject({
      kind: 'self_hosted', upstreamModel: 'Qwen/Qwen3-8B',
      staticEndpoints: [
        { address: 'http://127.0.0.1:8000', selectable: true },
        { address: 'http://127.0.0.1:8001', selectable: false },
      ],
      metricsCollectors: [{ active: 'vllm-metrics@builtin' }],
      l2Pipeline: {
        filter: [{ active: 'healthy@builtin' }],
        score: [{ active: 'least-request@builtin' }],
        pick: [{ active: 'pick@builtin' }],
      },
    })
    expect(JSON.stringify(pool.spec)).not.toContain('least-latency@builtin')
    expect(JSON.stringify(pool.spec)).not.toContain('gpu-usage@builtin')
    expect(drafts[2]).toMatchObject({ kind: 'route', name: 'my-public-model', entryId: 'self-entry' })
    expect(w.onUnpublished).toHaveBeenCalled()
    expect(w.onRefreshInventory).toHaveBeenCalled()
    await user.click(screen.getByTestId('wizard-go-publish'))
    expect(w.onGoPublish).toHaveBeenCalled()
  })

  it('App header Quick Setup Wizard opens the unified single EditorDialog', async () => {
    const user = userEvent.setup()
    render(<App useFixture />)
    const input = screen.getByTestId('token-input')
    await user.clear(input)
    await user.type(input, 'test-token')
    await user.click(screen.getByRole('button', { name: /sign in/i }))
    await user.click(await screen.findByTestId('header-quick-setup-wizard'))
    expect(await screen.findByTestId('quick-setup-wizard')).toBeInTheDocument()
    expect(screen.getByTestId('policy-wizard')).toBeInTheDocument()
    expect(screen.getAllByRole('dialog')).toHaveLength(1)
    await user.click(screen.getByTestId('wizard-path-external'))
    expect(screen.getByTestId('wizard-base-url')).toHaveValue('https://api.openai.com')
    expect(screen.getAllByRole('dialog')).toHaveLength(1)
  })
})

it('explains the draft boundary in Chinese before any write', async () => {
  localStorage.setItem(LOCALE_STORAGE_KEY, 'zh-CN')
  try {
    const { onCreate, onGoPublish } = renderWizard()
    expect(screen.getByTestId('quick-setup-wizard')).toHaveTextContent('预览并发布')
    await userEvent.setup().click(screen.getByRole('button', { name: /接入外部 API/ }))
    expect(screen.getByRole('button', { name: '继续' })).toBeEnabled()
    expect(screen.getByTestId('wizard-base-url')).toHaveValue('https://api.openai.com')
    expect(onCreate).not.toHaveBeenCalled()
    expect(onGoPublish).not.toHaveBeenCalled()
  } finally {
    localStorage.removeItem(LOCALE_STORAGE_KEY)
  }
})
