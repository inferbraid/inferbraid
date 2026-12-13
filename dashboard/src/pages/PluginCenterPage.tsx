import type { BuiltinPluginInfo } from '../api/types'
import type { WorkspaceView } from '../components/SideNav'
import { PluginCenterPanel } from '../components/plugins/PluginCenterPanel'

export interface PluginCenterPageProps {
  plugins: BuiltinPluginInfo[]
  registeredCount: number
  onOpenView: (view: WorkspaceView) => void
  /** Optional override for the "Go to mount page" destination. */
  onMountView?: (plugin: BuiltinPluginInfo) => WorkspaceView
}

export function PluginCenterPage({ plugins, registeredCount, onOpenView, onMountView }: PluginCenterPageProps) {
  return (
    <PluginCenterPanel
      plugins={plugins}
      registeredCount={registeredCount}
      onOpenView={onOpenView}
      onMountView={onMountView}
    />
  )
}
