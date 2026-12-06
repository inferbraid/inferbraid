import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { AdminClient, AdminAPIError } from './api/client'
import {
  createAdminFixtureFetch,
  createDefaultFixtureState,
  type FixtureState,
} from './api/fixture'
import type {
  BackendPool,
  BackendPoolSpec,
  CallerKeyWrite,
  Credential,
  Entry,
  EntrySpec,
  ListedResource,
  ModelRoute,
  ModelRouteSpec,
  Release,
  ResourceKind,
  Status,
} from './api/types'
import { CallerKeysPanel } from './components/CallerKeysPanel'
import { CredentialForm } from './components/CredentialForm'
import { DeleteConfirm } from './components/DeleteConfirm'
import { EntryForm } from './components/EntryForm'
import { ExplainPanel } from './components/ExplainPanel'
import { PoolForm } from './components/PoolForm'
import { PublishPanel } from './components/PublishPanel'
import { ResourceWorkspace } from './components/ResourceWorkspace'
import { RouteForm } from './components/RouteForm'
import { SideNav, type WorkspaceView } from './components/SideNav'
import { SignIn } from './components/SignIn'
import { isUnauthorized } from './lib/conflicts'
import type { NewResource } from './lib/createResource'
import { resourceKey, resourceKindLabels } from './lib/resourceKey'
import { SessionTokenStore, assertNoSecretPersistence } from './lib/secrets'
import { knownNamespaces, namesInNamespace } from './lib/catalog'
import { formatHashRoute, isInspectableResourceView, parseHashRoute } from './lib/hashRoute'
import { getReleaseGroups } from './lib/release'
import { listSnapshotResources, readSnapshot, releaseSelections } from './lib/snapshot'

const pageCopy: Record<WorkspaceView, { title: string; description: string }> = {
  overview: {
    title: 'Get started',
    description: 'Each kind of draft has its own page. Nothing here changes live traffic until Publish succeeds.',
  },
  'caller-keys': {
    title: 'Caller API keys',
    description: 'Namespace-wide API keys that callers send to authenticate inference requests. Hot-synced immediately — no Publish required.',
  },
  entry: {
    title: 'Entries',
    description: 'The front door callers use: a host, and how they prove who they are.',
  },
  route: {
    title: 'Model routes',
    description: 'Which model name goes to which pool, plus L1 weighting / failover.',
  },
  pool: {
    title: 'Backend pools',
    description: 'Upstream targets after a route matches. Self-hosted pools also configure L2 endpoint scheduling here.',
  },
  credential: {
    title: 'Credentials',
    description: 'Secrets this gateway uses when it calls an upstream model. Callers do not send these.',
  },
  plugin: {
    title: 'Plugin versions',
    description: 'Plugins registered with Admin. Built-ins are chosen on an entry and do not need a row here.',
  },
  publish: {
    title: 'Publish a release',
    description: 'Preview, then publish. Draft edits stay off the live plan until this page shows a publish result.',
  },
  explain: {
    title: 'Explain & try',
    description: 'Dry-run routing on the active plan, or send a live chat through the data plane and inspect the response.',
  },
}

function isResourceView(view: WorkspaceView): view is ResourceKind {
  return view === 'entry' || view === 'route' || view === 'pool' || view === 'credential' || view === 'plugin'
}

async function loadWorkspace(client: AdminClient) {
  const [status, snapshot, builtinPlugins] = await Promise.all([
    client.getStatus(),
    client.getSnapshot(),
    client.listBuiltinPlugins().catch(() => []),
  ])
  return { status, snapshot: readSnapshot(snapshot.resources), builtinPlugins }
}

type Workspace = Awaited<ReturnType<typeof loadWorkspace>>

export interface AppProps {
  /** Injected client for tests; defaults to live Admin (or demo fixture when VITE_USE_FIXTURE=1). */
  client?: AdminClient
  /** Optional fetch override used when building the fixture/live client. */
  fetchImpl?: typeof fetch
  /** Demo fixture state when running without a live Admin. */
  fixtureState?: FixtureState
  useFixture?: boolean
}

export default function App({ client: injected, fetchImpl, fixtureState, useFixture }: AppProps) {
  const demo = useFixture ?? import.meta.env.VITE_USE_FIXTURE === '1'
  const [fixture] = useState(() => fixtureState ?? createDefaultFixtureState())
  const [tokenStore] = useState(() => new SessionTokenStore())
  const [workspace, setWorkspace] = useState<Workspace | null>(null)
  const client = useMemo(() => {
    if (injected) return injected
    if (demo) {
      return new AdminClient({
        getToken: () => tokenStore.get(),
        fetchImpl: fetchImpl ?? createAdminFixtureFetch(fixture),
      })
    }
    return new AdminClient({
      baseUrl: import.meta.env.VITE_ADMIN_BASE_URL ?? '',
      getToken: () => tokenStore.get(),
      fetchImpl,
    })
  }, [injected, demo, fixture, fetchImpl, tokenStore])

  useEffect(() => {
    if (demo || injected) return
    let cancelled = false
    void (async () => {
      try {
        const authenticated = await client.checkSession()
        if (!authenticated || cancelled) return
        const loaded = await loadWorkspace(client)
        if (!cancelled) setWorkspace(loaded)
      } catch {
        // Session invalid or expired; stay on SignIn.
      }
    })()
    return () => { cancelled = true }
  }, [client, demo, injected])

  async function signIn(token: string) {
    try {
      assertNoSecretPersistence(localStorage)
      assertNoSecretPersistence(sessionStorage)
      if (!demo) {
        const mode = await client.createSession(token)
        if (mode === 'cookie') {
          tokenStore.clear()
        } else {
          tokenStore.set(token)
        }
      } else {
        tokenStore.set(token)
      }
      setWorkspace(await loadWorkspace(client))
    } catch (err) {
      tokenStore.clear()
      if (isUnauthorized(err) && !(err instanceof AdminAPIError)) {
        throw new Error('Unauthorized — Admin rejected the credentials')
      }
      throw err
    }
  }

  return workspace ? (
    <AdminWorkspace
      client={client}
      initial={workspace}
      demo={demo}
      onSignOut={() => {
        tokenStore.clear()
        if (!demo) void client.deleteSession()
        if (typeof window !== 'undefined' && window.location.hash) {
          window.history.replaceState(null, '', window.location.pathname + window.location.search)
        }
        setWorkspace(null)
      }}
    />
  ) : (
    <SignIn onSignIn={signIn} />
  )
}

type Detail =
  | { kind: 'entry'; value: Entry }
  | { kind: 'pool'; value: BackendPool }
  | { kind: 'credential'; value: Credential }
  | { kind: 'route'; value: ModelRoute }

function AdminWorkspace({ client, initial, demo, onSignOut }: {
  client: AdminClient
  initial: Workspace
  demo: boolean
  onSignOut: () => void
}) {
  const initialHash = useMemo(() => parseHashRoute(typeof window !== 'undefined' ? window.location.hash : ''), [])
  const [view, setView] = useState<WorkspaceView>(initialHash.view)
  const [snapshot, setSnapshot] = useState(initial.snapshot)
  const resources = useMemo(() => listSnapshotResources(snapshot), [snapshot])
  const [inspection, setInspection] = useState<{ resource: ListedResource; detail?: Detail; error?: string }>()
  const inspectionId = useRef(0)
  const [status, setStatus] = useState<Status>(initial.status)
  const [builtinPlugins, setBuiltinPlugins] = useState(initial.builtinPlugins)
  const [release, setRelease] = useState<Release | null>(null)
  const [deleteTarget, setDeleteTarget] = useState<ListedResource | null>(null)
  const [banner, setBanner] = useState<string | null>(null)
  const [refreshing, setRefreshing] = useState(false)
  const refreshId = useRef(0)
  const [deleting, setDeleting] = useState(false)
  const [deleteError, setDeleteError] = useState<string | null>(null)
  const [unpublishedEdits, setUnpublishedEdits] = useState(false)
  const page = pageCopy[view]
  const counts = useMemo(() => Object.fromEntries(
    (Object.keys(resourceKindLabels) as ResourceKind[]).map((kind) => [
      kind,
      kind === 'plugin'
        ? resources.filter((resource) => resource.kind === kind).length + builtinPlugins.length
        : resources.filter((resource) => resource.kind === kind).length,
    ]),
  ) as Record<ResourceKind, number>, [resources, builtinPlugins.length])

  function syncHash(next: { view: WorkspaceView; namespace?: string; name?: string }) {
    if (typeof window === 'undefined') return
    const encoded = formatHashRoute(next)
    if (window.location.hash !== encoded) {
      window.history.replaceState(null, '', encoded)
    }
  }

  function openView(next: WorkspaceView) {
    setView(next)
    setBanner(null)
    syncHash({ view: next })
    if (isResourceView(next) && inspection && inspection.resource.kind !== next) {
      inspectionId.current++
      setInspection(undefined)
    }
  }

  async function refreshResources() {
    const id = ++refreshId.current
    const refreshed = await loadWorkspace(client)
    if (id !== refreshId.current) return
    setStatus(refreshed.status)
    setSnapshot(refreshed.snapshot)
    setBuiltinPlugins(refreshed.builtinPlugins)
  }

  async function refreshInventory() {
    setRefreshing(true)
    setBanner(null)
    try {
      await refreshResources()
      setBanner('Inventory refreshed.')
    } catch (err) {
      setBanner(err instanceof Error ? `Inventory refresh failed: ${err.message}` : 'Inventory refresh failed.')
    } finally {
      setRefreshing(false)
    }
  }

  async function refreshAfterWrite() {
    try {
      await refreshResources()
    } catch {
      setBanner('Change saved, but inventory refresh failed.')
    }
  }

  async function createResource(resource: NewResource) {
    const { namespace, name, kind } = resource
    // A PUT without If-Match creates a new declaration; Admin rejects an existing name.
    switch (kind) {
      case 'entry':
        await client.putEntry(namespace, name, resource.spec)
        break
      case 'pool':
        await client.putPool(namespace, name, resource.spec)
        break
      case 'route':
        await client.putRoute(namespace, resource.entryId, name, resource.spec)
        break
      case 'credential':
        await client.putCredential(namespace, name, resource.write)
        break
    }
    setUnpublishedEdits(true)
    setBanner(`${resourceKindLabels[kind]} ${namespace}/${name} saved as a draft. It is not live until you publish.`)
    await refreshAfterWrite()
  }

  async function refreshGroupStatus() {
    try {
      setStatus(await client.getStatus())
    } catch {
      setBanner('Release group status could not be refreshed.')
    }
  }

  const selectResource = useCallback(async (resource: ListedResource) => {
    const { kind, meta: { namespace, name } } = resource
    if (kind === 'plugin') return
    if (typeof window !== 'undefined') {
      const encoded = formatHashRoute({ view: kind, namespace, name })
      if (window.location.hash !== encoded) {
        window.history.replaceState(null, '', encoded)
      }
    }
    const id = ++inspectionId.current
    setInspection({ resource })
    setBanner(null)
    try {
      let detail: Detail
      if (kind === 'entry') {
        detail = { kind, value: await client.getEntry(namespace, name) }
      } else if (kind === 'pool') {
        detail = { kind, value: await client.getPool(namespace, name) }
      } else if (kind === 'credential') {
        detail = { kind, value: await client.getCredential(namespace, name) }
      } else {
        // Route snapshot rows carry entryId in summary as entry=…; load via listing lookup.
        const listed = snapshot.routes.find((route) =>
          route.meta.namespace === namespace && route.meta.name === name,
        )
        if (!listed) throw new Error('Route not found in the current snapshot.')
        detail = { kind: 'route', value: await client.getRoute(namespace, listed.entryId, name) }
      }
      if (id === inspectionId.current) setInspection({ resource, detail })
    } catch (err) {
      if (id === inspectionId.current) {
        setInspection({ resource, error: err instanceof Error ? err.message : 'Unable to load resource.' })
      }
    }
  }, [client, snapshot.routes])

  // Restore deep-linked resource from URL hash once on mount, and follow hashchange.
  const restoredHashRef = useRef(false)
  useEffect(() => {
    if (restoredHashRef.current) return
    restoredHashRef.current = true
    if (isInspectableResourceView(initialHash.view) && initialHash.namespace && initialHash.name) {
      const match = resources.find((item) => (
        item.kind === initialHash.view &&
        item.meta.namespace === initialHash.namespace &&
        item.meta.name === initialHash.name
      ))
      if (match) {
        queueMicrotask(() => { void selectResource(match) })
      }
    }
  }, [initialHash, resources, selectResource])

  useEffect(() => {
    if (typeof window === 'undefined') return
    function onHashChange() {
      const parsed = parseHashRoute(window.location.hash)
      setView(parsed.view)
      if (isInspectableResourceView(parsed.view) && parsed.namespace && parsed.name) {
        const match = resources.find((item) => (
          item.kind === parsed.view &&
          item.meta.namespace === parsed.namespace &&
          item.meta.name === parsed.name
        ))
        if (match) {
          void selectResource(match)
          return
        }
      }
      inspectionId.current++
      setInspection(undefined)
    }
    window.addEventListener('hashchange', onHashChange)
    return () => window.removeEventListener('hashchange', onHashChange)
  }, [resources, selectResource])

  async function saveEntry(entry: Entry, spec: EntrySpec, ifMatch: string): Promise<Entry> {
    const saved = await client.putEntry(entry.meta.namespace, entry.meta.name, spec, ifMatch)
    setUnpublishedEdits(true)
    await refreshAfterWrite()
    return saved
  }

  async function savePool(pool: BackendPool, spec: BackendPoolSpec, ifMatch: string): Promise<BackendPool> {
    const saved = await client.putPool(pool.meta.namespace, pool.meta.name, spec, ifMatch)
    setUnpublishedEdits(true)
    await refreshAfterWrite()
    return saved
  }

  async function saveRoute(route: ModelRoute, spec: ModelRouteSpec, ifMatch: string): Promise<ModelRoute> {
    const saved = await client.putRoute(route.meta.namespace, route.entryId, route.meta.name, spec, ifMatch)
    setUnpublishedEdits(true)
    await refreshAfterWrite()
    return saved
  }

  const closeInspector = useCallback(() => {
    inspectionId.current++
    setInspection(undefined)
    if (typeof window !== 'undefined') {
      const encoded = formatHashRoute({ view })
      if (window.location.hash !== encoded) {
        window.history.replaceState(null, '', encoded)
      }
    }
  }, [view])

  async function confirmDelete() {
    if (!deleteTarget || deleting) return
    const r = deleteTarget
    setDeleting(true)
    setDeleteError(null)
    try {
      if (r.kind === 'entry') {
        await client.deleteEntry(r.meta.namespace, r.meta.name, r.meta.revision)
      } else if (r.kind === 'pool') {
        await client.deletePool(r.meta.namespace, r.meta.name, r.meta.revision)
      } else if (r.kind === 'credential') {
        await client.deleteCredential(r.meta.namespace, r.meta.name, r.meta.revision)
      } else if (r.kind === 'route') {
        const listed = snapshot.routes.find((route) =>
          route.meta.namespace === r.meta.namespace && route.meta.name === r.meta.name,
        )
        if (!listed) throw new Error('Route not found in the current snapshot.')
        await client.deleteRoute(r.meta.namespace, listed.entryId, r.meta.name, r.meta.revision)
      }
      setDeleteTarget(null)
      if (inspection && resourceKey(inspection.resource) === resourceKey(r)) {
        closeInspector()
      }
      try {
        await refreshResources()
        setUnpublishedEdits(true)
        setBanner(`Deleted ${r.kind} ${r.meta.namespace}/${r.meta.name}. The deletion is a draft until you publish.`)
      } catch {
        setBanner('Resource deleted, but the list could not be refreshed.')
      }
    } catch (err) {
      setDeleteError(err instanceof Error ? err.message : 'Delete failed.')
    } finally {
      setDeleting(false)
    }
  }

  const detail = inspection?.detail
  const inspectingThisView = Boolean(inspection && isResourceView(view) && inspection.resource.kind === view)
  const namespaces = knownNamespaces(resources)
  const entriesByNamespace: Record<string, string[]> = {}
  for (const ns of namespaces) {
    entriesByNamespace[ns] = namesInNamespace(resources, 'entry', ns)
  }
  const knownModels = Array.from(
    new Set(snapshot.routes.map((route) => route.spec?.model).filter((model): model is string => Boolean(model))),
  ).sort()

  async function saveCallerKey(
    namespace: string,
    name: string,
    write: CallerKeyWrite,
    ifMatch?: string,
  ) {
    const res = await client.putCallerKey(namespace, name, write, ifMatch)
    await refreshAfterWrite()
    return res
  }

  async function deleteCallerKey(namespace: string, name: string, ifMatch: string) {
    await client.deleteCallerKey(namespace, name, ifMatch)
    await refreshAfterWrite()
    setBanner(`Deleted caller API key ${namespace}/${name}. Access was revoked immediately.`)
  }

  return (
    <div className="min-h-dvh lg:grid lg:grid-cols-[16.5rem_minmax(0,1fr)]">
      <SideNav
        view={view}
        counts={counts}
        callerKeyCount={snapshot.callerKeys.length}
        unpublished={unpublishedEdits}
        demo={demo}
        onOpen={openView}
        onSignOut={onSignOut}
      />
      <div className="min-w-0">
      <header className="border-b border-slate-200 bg-white px-4 py-5 sm:px-7">
        <h1 className="text-2xl font-semibold tracking-tight text-slate-950">{page.title}</h1>
        <p className="muted mt-1 max-w-3xl">{page.description}</p>
      </header>

      <main className="mx-auto max-w-[1100px] space-y-5 px-4 py-6 sm:px-7">
        {banner ? <p className="banner" role="status">{banner}</p> : null}

        {view === 'caller-keys' ? (
          <CallerKeysPanel
            callerKeys={snapshot.callerKeys}
            namespaces={namespaces}
            entriesByNamespace={entriesByNamespace}
            knownModels={knownModels}
            refreshing={refreshing}
            onRefresh={() => void refreshInventory()}
            onSave={saveCallerKey}
            onDelete={deleteCallerKey}
          />
        ) : null}

        {view === 'overview' || isResourceView(view) ? (
          <ResourceWorkspace
            view={view}
            resources={resources}
            builtinPlugins={builtinPlugins}
            status={status}
            selectedKey={inspectingThisView && inspection ? resourceKey(inspection.resource) : undefined}
            selectedResource={inspectingThisView ? inspection?.resource : undefined}
            refreshing={refreshing}
            onRefresh={() => void refreshInventory()}
            onCreate={createResource}
            onSelect={(resource) => void selectResource(resource)}
            onCloseInspector={closeInspector}
            onDeleteRequest={(resource) => { setDeleteError(null); setDeleteTarget(resource) }}
            onOpenView={openView}
            loading={Boolean(inspectingThisView && !detail && !inspection?.error)}
            error={inspectingThisView ? inspection?.error : undefined}
          >
            {detail?.kind === 'entry' ? (
              <EntryForm
                key={`${detail.value.meta.namespace}/${detail.value.meta.name}`}
                entry={detail.value}
                groups={getReleaseGroups(status).map((group) => group.releaseGroup)}
                onSave={(spec, revision) => saveEntry(detail.value, spec, revision)}
              />
            ) : null}
            {detail?.kind === 'pool' ? (
              <PoolForm
                key={`${detail.value.meta.namespace}/${detail.value.meta.name}`}
                pool={detail.value}
                credentials={namesInNamespace(resources, 'credential', detail.value.meta.namespace)}
                onSave={(spec, revision) => savePool(detail.value, spec, revision)}
              />
            ) : null}
            {detail?.kind === 'route' ? (
              <RouteForm
                key={`${detail.value.meta.namespace}/${detail.value.entryId}/${detail.value.meta.name}`}
                route={detail.value}
                pools={namesInNamespace(resources, 'pool', detail.value.meta.namespace)}
                onSave={(spec, revision) => saveRoute(detail.value, spec, revision)}
              />
            ) : null}
            {detail?.kind === 'credential' ? (
              <CredentialForm
                key={`${detail.value.meta.namespace}/${detail.value.meta.name}`}
                existing={detail.value}
                onSubmit={async (write) => {
                  const { namespace, name, revision } = detail.value.meta
                  const id = inspectionId.current
                  const saved = await client.putCredential(namespace, name, write, revision)
                  setUnpublishedEdits(true)
                  if (id === inspectionId.current) {
                    setInspection((current) => current && { ...current, detail: { kind: 'credential', value: saved } })
                  }
                  await refreshAfterWrite()
                }}
              />
            ) : null}
          </ResourceWorkspace>
        ) : null}

        {view === 'publish' ? (
          <PublishPanel
            status={status}
            release={release}
            buildSelections={(releaseGroup) => releaseSelections(snapshot, releaseGroup)}
            onPreview={(input) => client.previewRelease(input)}
            unpublishedEdits={unpublishedEdits}
            onPublish={async (input) => {
              const created = await client.createRelease(input)
              setRelease(created)
              setUnpublishedEdits(false)
              await refreshGroupStatus()
              return created
            }}
            onRefreshRelease={async (id) => {
              const next = await client.getRelease(id)
              setRelease(next)
              await refreshGroupStatus()
              return next
            }}
          />
        ) : null}

        {view === 'explain' ? (
          <ExplainPanel
            entries={snapshot.entries.map((entry) => ({ namespace: entry.meta.namespace, name: entry.meta.name }))}
            models={snapshot.routes.map((route) => route.spec?.model).filter((model): model is string => Boolean(model))}
            onExplain={(input) => client.explain(input)}
          />
        ) : null}
      </main>
      </div>

      <DeleteConfirm
        open={Boolean(deleteTarget)}
        resourceName={deleteTarget ? `${deleteTarget.meta.namespace}/${deleteTarget.meta.name}` : ''}
        source={deleteTarget?.meta.source}
        busy={deleting}
        error={deleteError}
        onCancel={() => setDeleteTarget(null)}
        onConfirm={() => void confirmDelete()}
      />
    </div>
  )
}
