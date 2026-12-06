import type {
  BackendPool, CallerKey, Credential, Entry, ListedResource, ModelRoute, PluginMount, PluginVersion,
  ResourceKind, ResourceMeta, ResourceSelection,
} from '../api/types'

export function readSnapshot(resources: unknown) {
  const raw = resources && typeof resources === 'object' ? resources as Record<string, unknown> : {}
  return {
    entries: declarations<Entry>(raw.entries),
    routes: declarations<ModelRoute>(raw.routes),
    pools: declarations<BackendPool>(raw.pools),
    credentials: declarations<Credential>(raw.credentials),
    callerKeys: declarations<CallerKey>(raw.callerKeys),
    plugins: declarations<PluginVersion>(raw.plugins),
  }
}

function declarations<T extends { meta: ResourceMeta }>(items: unknown): T[] {
  if (!Array.isArray(items)) return []
  return items.filter((item: T | null) =>
    typeof item?.meta?.namespace === 'string' &&
    typeof item.meta.name === 'string' && item.meta.name !== '' &&
    typeof item.meta.revision === 'string' && item.meta.revision !== '',
  )
}

type SnapshotResources = ReturnType<typeof readSnapshot>

export function listSnapshotResources(snapshot: SnapshotResources): ListedResource[] {
  return [
    ...snapshot.entries.map(({ meta, spec }) => ({
      kind: 'entry' as const, meta, summary: spec ? `${spec.host ?? ''}${spec.pathPrefix ?? ''}` : '',
    })),
    ...snapshot.routes.map(({ meta, entryId }) => ({
      kind: 'route' as const, meta, summary: `entry=${entryId}`,
    })),
    ...snapshot.pools.map(({ meta, spec }) => ({
      kind: 'pool' as const, meta, summary: spec?.kind ? `kind=${spec.kind}` : '',
    })),
    ...snapshot.credentials.map(({ meta, versions }) => ({
      kind: 'credential' as const, meta, summary: `${versions?.length ?? 0} version(s)`,
    })),
    ...snapshot.plugins.map(({ meta, spec }) => ({
      kind: 'plugin' as const, meta, displayName: spec?.version ? `${meta.name}@${spec.version}` : meta.name,
      summary: 'plugin version',
    })),
  ]
}

export function releaseSelections(snapshot: SnapshotResources, group: string): ResourceSelection[] {
  const entries = snapshot.entries.filter(({ spec }) => spec && (spec.releaseGroup || 'default') === group)
  if (!entries.length) {
    throw new Error(`No entries for release group "${group}" in the current Admin snapshot.`)
  }
  const entryKeys = new Set(entries.map(({ meta }) => namespaced(meta.namespace, meta.name)))
  const routes = snapshot.routes.filter(({ meta, entryId }) => entryKeys.has(namespaced(meta.namespace, entryId)))
  const poolRefs = new Set<string>()
  const credentialRefs = new Set<string>()
  const pluginRefs = new Set<string>()

  function addMounts(namespace: string, ...mounts: (PluginMount | undefined)[]) {
    for (const mount of mounts) {
      if (mount?.active && !mount.active.endsWith('@builtin')) {
        pluginRefs.add(namespaced(namespace, mount.active))
      }
    }
  }

  for (const { meta: { namespace }, spec } of entries) {
    addMounts(namespace, spec.protocol, spec.primaryAuth, ...(spec.authPipeline ?? []), ...(spec.observerPlugins ?? []))
  }
  for (const { meta: { namespace }, spec } of routes) {
    for (const { pool } of spec?.targets ?? []) addLocalReference(poolRefs, namespace, pool)
    const l1 = spec?.l1Pipeline
    addMounts(
      namespace, ...(spec?.requestAdmitPipeline ?? []),
      ...(l1?.match ?? []), ...(l1?.filter ?? []), ...(l1?.admit ?? []), ...(l1?.failover ?? []),
    )
  }
  const pools = snapshot.pools.filter(({ meta }) => poolRefs.has(namespaced(meta.namespace, meta.name)))
  for (const { meta: { namespace }, spec } of pools) {
    addLocalReference(credentialRefs, namespace, spec?.credentialRef)
    addMounts(namespace, spec?.protocol, ...(spec?.metricsCollectors ?? []))
    if (spec?.kind === 'self_hosted') {
      const l2 = spec.l2Pipeline
      addMounts(namespace, ...(l2?.filter ?? []), ...(l2?.score ?? []), ...(l2?.pick ?? []), ...(l2?.postSchedule ?? []))
    }
  }

  return [
    ...entries.map(({ meta }) => selection('entry', meta)),
    // Entry and ModelRoute already expose their Store names in meta.name.
    ...routes.map(({ meta }) => selection('route', meta)),
    ...pools.map(({ meta }) => selection('pool', meta)),
    ...snapshot.credentials
      .filter(({ meta }) => credentialRefs.has(namespaced(meta.namespace, meta.name)))
      .map(({ meta }) => selection('credential', meta)),
    ...snapshot.plugins.flatMap(({ meta, spec }) => {
      if (!spec?.version) return []
      // PluginVersion uses name@version in the Store but returns a bare meta.name.
      const name = `${meta.name}@${spec.version}`
      return pluginRefs.has(namespaced(meta.namespace, name)) ? [selection('plugin', meta, name)] : []
    }),
  ]
}

function namespaced(namespace: string, name: string): string {
  return JSON.stringify([namespace || 'default', name])
}

function addLocalReference(refs: Set<string>, namespace: string, reference?: string) {
  if (!reference) return
  const [first, second, ...rest] = reference.split('/')
  if (second === undefined) {
    refs.add(namespaced(namespace, first))
  } else if (first === (namespace || 'default') && second && rest.length === 0) {
    refs.add(namespaced(namespace, second))
  }
}

function selection(kind: ResourceKind, meta: ResourceMeta, name = meta.name): ResourceSelection {
  return { namespace: meta.namespace, kind, name, revision: meta.revision }
}
