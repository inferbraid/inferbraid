import type { BuiltinPluginInfo } from '../../api/types'
import type { WorkspaceView } from '../SideNav'

export function mountView(plugin: BuiltinPluginInfo): WorkspaceView {
  switch ((plugin.category ?? '').toLowerCase()) {
    case 'l1': return 'route'
    case 'l2':
    case 'metrics_collector': return 'pool'
    case 'upstream_executor': return 'plugin'
    default: return 'entry'
  }
}
