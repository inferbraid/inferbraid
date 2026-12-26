import { PluginCenterPanel, type PluginCenterPanelProps } from '../components/plugins/PluginCenterPanel'

export type PluginCenterPageProps = PluginCenterPanelProps

export function PluginCenterPage(props: PluginCenterPageProps) {
  return <PluginCenterPanel {...props} />
}
