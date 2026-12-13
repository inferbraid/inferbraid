import type { BackendPool, ListedResource, ModelRoute, PluginMount } from '../../api/types'

export interface ResourceReference {
  /** Human readable referencing resource, e.g. "route default/demo-model". */
  label: string
  /** Declaration field holding the reference. */
  field: string
}

/**
 * Local, best-effort dependency list for the delete confirmation. Admin remains
 * authoritative: the UI never decides that a delete will succeed.
 */
export function findResourceReferences(
  target: ListedResource,
  context: { resources: ListedResource[]; pools?: BackendPool[]; routes?: ModelRoute[] },
): ResourceReference[] {
  const { namespace, name } = target.meta
  const refs: ResourceReference[] = []
  const routes = context.routes ?? []
  const pools = context.pools ?? []

  if (target.kind === 'pool') {
    for (const route of routes) {
      if (route.meta.namespace !== namespace) continue
      if ((route.spec?.targets ?? []).some((item) => localMatch(item.pool, namespace, name))) {
        refs.push({ label: `route ${route.meta.namespace}/${route.meta.name}`, field: 'spec.targets[].pool' })
      }
    }
  } else if (target.kind === 'credential') {
    for (const pool of pools) {
      if (pool.meta.namespace !== namespace) continue
      if (localMatch(pool.spec?.credentialRef, namespace, name)) {
        refs.push({ label: `pool ${pool.meta.namespace}/${pool.meta.name}`, field: 'spec.credentialRef' })
      }
    }
  } else if (target.kind === 'entry') {
    for (const route of routes) {
      if (route.meta.namespace === namespace && route.entryId === name) {
        refs.push({ label: `route ${route.meta.namespace}/${route.meta.name}`, field: 'entryId (route path)' })
      }
    }
    for (const row of context.resources) {
      if (row.kind !== 'route' || row.meta.namespace !== namespace) continue
      if (row.summary.includes(`entry=${name}`) && !refs.some((ref) => ref.label.endsWith(`/${row.meta.name}`))) {
        refs.push({ label: `route ${row.meta.namespace}/${row.meta.name}`, field: 'entryId (route path)' })
      }
    }
  } else if (target.kind === 'plugin') {
    const active = `${namespace}/${name}`
    for (const pool of pools) {
      const mounts = [
        pool.spec?.protocol, ...(pool.spec?.metricsCollectors ?? []),
        ...Object.values(pool.spec?.l2Pipeline ?? {}).flat(),
      ]
      if (mounts.some((mount: PluginMount | undefined) => mount?.active === active || mount?.active === name)) {
        refs.push({ label: `pool ${pool.meta.namespace}/${pool.meta.name}`, field: 'plugin mount' })
      }
    }
  }

  return refs
}

function localMatch(value: string | undefined, namespace: string, name: string): boolean {
  if (!value) return false
  return value === name || value === `${namespace}/${name}`
}

/** Route parent id from the listed-resource summary (`entry=…`). */
export function routeEntryId(row: ListedResource): string {
  const match = row.summary.match(/(?:^|\s)entry=([^\s]+)/)
  return match?.[1] ?? ''
}

/** Pool kind from the listed-resource summary (`kind=…`). */
export function poolKind(row: ListedResource): string {
  const match = row.summary.match(/(?:^|\s)kind=([^\s]+)/)
  return match?.[1] ?? ''
}
