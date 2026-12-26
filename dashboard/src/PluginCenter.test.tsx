import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { BuiltinPluginInfo } from './api/types'
import { PluginCenterPanel } from './components/plugins/PluginCenterPanel'

const plugins: BuiltinPluginInfo[] = [
  {
    name: 'healthy', version: 'builtin', category: 'l2', runtime: 'builtin', key: 'healthy@builtin',
    stages: ['Filter'], publishable: true, state: 'executable', displayName: 'Healthy endpoints',
    sensitivePolicy: 'deny', schemaStatus: 'approved',
    configSchema: { type: 'object', properties: { minimum: { type: 'integer', description: 'Minimum health' } } },
  },
  {
    name: 'session-sticky', version: 'builtin', category: 'l2', runtime: 'builtin', key: 'session-sticky@builtin',
    stages: ['Score'], publishable: false, state: 'registered', note: 'formal request path not wired',
  },
  {
    name: 'telemetry', version: 'builtin', category: 'observer', runtime: 'builtin', key: 'telemetry@builtin',
    stages: ['ConsumeEvents'], publishable: false, state: 'registered', note: 'host-managed built-in request telemetry sink',
  },
  {
    name: 'l2-score-grpc', version: 'v1', category: 'l2', runtime: 'grpc', key: 'l2-score-grpc@v1',
    stages: ['Score'], publishable: true, state: 'executable', note: 'installed via --plugin-catalog-file',
  },
  {
    name: 'upstream-exec', version: 'builtin', category: 'upstream_executor', runtime: 'builtin',
    key: 'upstream-exec@builtin', stages: ['Execute'], publishable: false, state: 'registered',
    note: 'Host-managed upstream executor selected automatically by execution plan',
  },
]

describe('plugin center', () => {
  it('filters by source and category and keeps registered-only cards read-only', async () => {
    const user = userEvent.setup()
    const onOpenView = vi.fn()
    render(<PluginCenterPanel plugins={plugins} registeredCount={2} onOpenView={onOpenView} />)
    expect(screen.getByTestId('plugin-card-healthy@builtin')).toHaveTextContent('Publishable')
    expect(screen.getByTestId('plugin-readonly-session-sticky@builtin')).toHaveTextContent(/cannot be mounted/)
    expect(screen.getByTestId('plugin-state-telemetry@builtin')).toHaveTextContent('Host-Managed')
    const stickyCard = within(screen.getByTestId('plugin-card-session-sticky@builtin'))
    const note = stickyCard.getByText('formal request path not wired')
    expect(note).not.toBeVisible()
    await user.click(stickyCard.getByText('Catalog note (original)'))
    expect(note).toBeVisible()

    await user.selectOptions(screen.getByTestId('plugin-source-filter'), 'external')
    expect(screen.getByTestId('plugin-card-l2-score-grpc@v1')).toBeInTheDocument()
    expect(screen.queryByTestId('plugin-card-healthy@builtin')).not.toBeInTheDocument()
    await user.selectOptions(screen.getByTestId('plugin-source-filter'), 'all')
    await user.click(screen.getByTestId('plugin-category-upstream_executor'))
    expect(screen.getByTestId('plugin-card-upstream-exec@builtin')).toBeInTheDocument()

    await user.click(screen.getByTestId('register-plugin-version'))
    expect(onOpenView).toHaveBeenCalledWith('plugin')
  })

  it('opens a Drawer with the same Schema editor and a mount-page shortcut', async () => {
    const user = userEvent.setup()
    const onOpenView = vi.fn()
    render(<PluginCenterPanel plugins={plugins} registeredCount={2} onOpenView={onOpenView} />)
    await user.click(screen.getByTestId('plugin-schema-healthy@builtin'))
    const drawer = await screen.findByTestId('plugin-schema-drawer')
    expect(within(drawer).getByTestId('schema-config-editor')).toBeInTheDocument()
    expect(within(drawer).getByTestId('schema-tab-json')).toBeInTheDocument()
    expect(within(drawer).getByTestId('plugin-schema-json')).toHaveTextContent('Minimum health')
    await user.click(within(drawer).getByTestId('plugin-drawer-goto-mount'))
    expect(onOpenView).toHaveBeenCalledWith('pool')
    expect(screen.queryByTestId('plugin-schema-drawer')).not.toBeInTheDocument()
  })
})
