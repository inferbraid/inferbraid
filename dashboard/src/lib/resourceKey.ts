import type { ListedResource, ResourceKind } from '../api/types'

export const resourceKindLabels = {
  entry: 'Entry',
  route: 'Model route',
  pool: 'Backend pool',
  credential: 'Credential',
  plugin: 'Plugin version',
} satisfies Record<ResourceKind, string>

export function resourceKey(r: ListedResource): string {
  return JSON.stringify([r.kind, r.meta.namespace, r.displayName ?? r.meta.name])
}
