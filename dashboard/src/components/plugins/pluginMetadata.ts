import type { BuiltinPluginInfo } from '../../api/types'
import { pluginState } from '../../lib/pluginSchema'

// The Admin path supplies version. Never spread catalog data into a declaration.
export function pluginMetadata(item: BuiltinPluginInfo) {
  const { category, implementationId, stages, schemaStatus, sensitivePolicy } = item
  if (item.runtime !== 'grpc' || pluginState(item) !== 'Publishable' ||
      (schemaStatus !== 'missing' && schemaStatus !== 'unapproved') || sensitivePolicy !== 'unknown' ||
      typeof implementationId !== 'string' || !/^[A-Za-z0-9_][A-Za-z0-9_.-]*(\/[A-Za-z0-9_][A-Za-z0-9_.-]*)*$/.test(implementationId) ||
      !Array.isArray(stages) || !stages.length || !stages.every(stage => typeof stage === 'string' && /^[A-Za-z]+$/.test(stage)) ||
      typeof category !== 'string' || !/^[a-z][a-z_0-9]*$/.test(category)) return
  return { category, carrier: 'grpc', implementationId, stages }
}
