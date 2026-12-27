import { mountView } from './components/plugins/pluginMountView'
import { PluginDeclarations } from './components/PluginDeclarations'
import { ExecutionEvidence } from './components/ExecutionEvidence'
import { ReleaseDetail } from './components/releases/ReleaseLink'
import { issueText as localizedIssue } from './i18n/observationIssues'
import { actionIssue, expired, scopedReadIssue, grantKey, type Capabilities } from './lib/capabilities'
import { useAdminCard } from './lib/useAdminCard'
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { WandSparkles } from 'lucide-react'
import { AdminClient, AdminAPIError } from './api/client'
import {
  createAdminFixtureFetch,
  createDefaultFixtureState,
  type FixtureState,
} from './api/fixture'
import type {
  BackendPool,
  BackendPoolSpec,
  BuiltinPluginInfo,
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
import { CallerKeysPanel, SubjectUsage } from './components/CallerKeysPanel'
import { CredentialForm } from './components/CredentialForm'
import { DeleteConfirm } from './components/DeleteConfirm'
import { EntryForm, type EntryRouteSummary } from './components/EntryForm'
import { ExplainPanel } from './components/ExplainPanel'
import { PoolForm } from './components/PoolForm'
import { PublishPanel, type PublishTab } from './components/PublishPanel'
import { QuickSetupWizard } from './components/wizard/QuickSetupWizard'
import { ResourceWorkspace } from './components/ResourceWorkspace'
import { findResourceReferences } from './components/common/references'
import type { ModelSyncDraft } from './components/pools/ModelSyncDialog'
import type { PlaygroundModelRoute } from './components/playground/PlaygroundPanel'
import { LogsPage } from './pages/LogsPage'
import { entryAddress } from './lib/entryAddress'
import { ModelsHubPage, type ModelRow } from './pages/ModelsHubPage'
import { OverviewPage } from './pages/OverviewPage'
import { PluginCenterPage } from './pages/PluginCenterPage'
import { ReleasesHistoryPage } from './pages/ReleasesHistoryPage'
import { RevocationsPage } from './pages/RevocationsPage'
import { RouteForm } from './components/RouteForm'
import { SideNav, type WorkspaceView } from './components/SideNav'
import { SignIn } from './components/SignIn'
import { LocaleProvider, useI18n, type TranslationKey } from './i18n'
import { denied, queryFailure } from './lib/availability'
import { isUnauthorized } from './lib/conflicts'
import type { NewResource } from './lib/createResource'
import { resourceKey, resourceKindLabels } from './lib/resourceKey'
import { SessionTokenStore, assertNoSecretPersistence } from './lib/secrets'
import { knownNamespaces, namesInNamespace } from './lib/catalog'
import { defaultDataBaseUrl } from './lib/dataPlane'
import {
  formatCanonicalHashRoute, formatHashRoute, isInspectableResourceView, parseHashRoute,
  type HashRoute, type LogsHashFilter,
} from './lib/hashRoute'
import { getReleaseGroups } from './lib/release'
import { hasExplicitSelect, listSnapshotResources, readSnapshot, releaseSelections } from './lib/snapshot'

const pageCopy: Record<WorkspaceView, { title: TranslationKey; description: TranslationKey }> = {
  overview: { title: 'page.overview.title', description: 'page.overview.description' },
  logs: { title: 'page.logs.title', description: 'page.logs.description' },
  models: { title: 'page.models.title', description: 'page.models.description' },
  'caller-keys': { title: 'page.caller-keys.title', description: 'page.caller-keys.description' },
  entry: { title: 'page.entry.title', description: 'page.entry.description' },
  route: { title: 'page.route.title', description: 'page.route.description' },
  pool: { title: 'page.pool.title', description: 'page.pool.description' },
  credential: { title: 'page.credential.title', description: 'page.credential.description' },
  plugin: { title: 'page.plugin.title', description: 'page.plugin.description' },
  plugins: { title: 'page.plugins.title', description: 'page.plugins.description' },
  publish: { title: 'page.publish.title', description: 'page.publish.description' },
  releases: { title: 'page.releases.title', description: 'page.releases.description' },
  revocations: { title: 'page.revocations.title', description: 'page.revocations.description' },
  explain: { title: 'page.explain.title', description: 'page.explain.description' },
}

function isResourceView(view: WorkspaceView): view is ResourceKind {
  return view === 'entry' || view === 'route' || view === 'pool' || view === 'credential' || view === 'plugin'
}

const emptyCatalog = 'The catalog is empty. Enablement is unknown.'

function useWorkspaceText() {
  const { t, locale } = useI18n()
  const zh = locale === 'zh-CN'
  function issueText(issue: string) {
    if (issue === 'Checking access…') return t('workspace.check')
    if (zh && issue === emptyCatalog) return '插件目录为空，无法确认启用状态。'
    return localizedIssue(issue, locale)
  }
  return { t, zh, issueText }
}

function AccessNotice({ issue, onRetry, onSignOut }: { issue: string; onRetry: () => void; onSignOut: () => void }) {
  const { t, issueText } = useWorkspaceText()
  return (
    <section className="panel panel-body mx-auto mt-16 max-w-lg">
      <h1>{t('workspace.permissions')}</h1><p role="alert">{issueText(issue)}</p>
      <div className="flex flex-wrap gap-2">
        <button className="btn btn-primary" disabled={issue === 'Checking access…'} onClick={onRetry}>{t('workspace.refresh')}</button>
        <button className="btn" onClick={onSignOut}>{t('nav.signOut')}</button>
      </div>
    </section>
  )
}

type Workspace = { access: Capabilities; issue?: never } | { access?: never; issue: string }

async function loadWorkspace(client: AdminClient): Promise<Workspace> {
  try {
    return { access: await client.getCapabilities() }
  } catch (error) {
    if (error instanceof AdminAPIError && error.status === 401) throw error
    return { issue: queryFailure(error) }
  }
}

const nouns = { entry: 'entries', route: 'routes', pool: 'pools', credential: 'credentials', plugin: 'plugins' }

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
  const sessionId = useRef(0)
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
    const session = sessionId
    const id = ++session.current
    void (async () => {
      try {
        const authenticated = await client.checkSession()
        if (!authenticated || id !== sessionId.current) return
        const loaded = await loadWorkspace(client)
        if (id === sessionId.current) setWorkspace(loaded)
      } catch {
        // Session invalid or expired; stay on SignIn.
      }
    })()
    return () => { session.current++ }
  }, [client, demo, injected])

  async function signIn(token: string) {
    const id = ++sessionId.current
    try {
      assertNoSecretPersistence(localStorage)
      assertNoSecretPersistence(sessionStorage)
      if (!demo) {
        const mode = await client.createSession(token)
        if (id !== sessionId.current) return
        if (mode === 'cookie') {
          tokenStore.clear()
        } else {
          tokenStore.set(token)
        }
      } else {
        tokenStore.set(token)
      }
      const loaded = await loadWorkspace(client)
      if (id === sessionId.current) setWorkspace(loaded)
    } catch (err) {
      tokenStore.clear()
      if (isUnauthorized(err) && !(err instanceof AdminAPIError)) {
        throw new Error('Unauthorized — Admin rejected the credentials')
      }
      throw err
    }
  }

  const signOut = useCallback(() => {
    sessionId.current++
    tokenStore.clear()
    if (!demo) void client.deleteSession()
    window.history.replaceState(null, '', window.location.pathname + window.location.search)
    setWorkspace(null)
  }, [client, demo, tokenStore])

  const recheck = useCallback(async () => {
    const id = ++sessionId.current
    setWorkspace({ issue: 'Checking access…' })
    try {
      const next = await loadWorkspace(client)
      if (id === sessionId.current) setWorkspace(next)
    } catch {
      if (id === sessionId.current) signOut()
    }
  }, [client, signOut])

  useEffect(() => {
    if (!workspace?.access) return
    const id = sessionId.current
    const lifetime = Date.parse(workspace.access.expiresAt) - Date.now()
    let active = true
    const valid = () => active && id === sessionId.current
    const refresh = window.setTimeout(async () => {
      try {
        const next = await loadWorkspace(client)
        if (valid()) setWorkspace(next)
      } catch {
        if (valid()) signOut()
      }
    }, Math.min(2_147_483_647, Math.max(0, lifetime * 0.8)))
    const expire = window.setTimeout(() => {
      if (valid()) void recheck()
    }, Math.min(2_147_483_647, Math.max(0, lifetime)))
    return () => {
      active = false
      window.clearTimeout(refresh)
      window.clearTimeout(expire)
    }
  }, [workspace, recheck, client, signOut])

  return (
    <LocaleProvider>
      {workspace?.access ? (
        <AdminWorkspace key={grantKey(workspace.access)} onGrantsChanged={recheck} client={client} access={workspace.access} demo={demo} onSignOut={signOut} />
      ) : workspace ? (
        <AccessNotice issue={workspace.issue} onRetry={() => void recheck()} onSignOut={signOut} />
      ) : <SignIn onSignIn={signIn} />}
    </LocaleProvider>
  )
}

type Detail =
  | { kind: 'entry'; value: Entry }
  | { kind: 'pool'; value: BackendPool }
  | { kind: 'credential'; value: Credential }
  | { kind: 'route'; value: ModelRoute }

function AdminWorkspace({ client: baseClient, access, demo, onSignOut, onGrantsChanged }: {
  client: AdminClient
  access: Capabilities
  demo: boolean
  onSignOut: () => void
  onGrantsChanged: () => void
}) {
  const active = useRef(true)
  useEffect(() => {
    active.current = true
    return () => { active.current = false }
  }, [])
  const [client] = useState(() => baseClient.forSession(access, () => {
    if (active.current) onSignOut()
  }, () => active.current, () => {
    if (!active.current) return
    active.current = false
    onGrantsChanged()
  }))
  useLayoutEffect(() => client.renew(access), [client, access])
  const query = new URLSearchParams(window.location.search)
  if (query.has('releaseId')) return <ReleaseDetail client={client} id={query.get('releaseId') ?? ''} group={query.get('releaseGroup') ?? ''} onSignOut={onSignOut} />
  return <WorkspaceContent client={client} access={access} demo={demo} onSignOut={onSignOut} />
}

function WorkspaceContent({ client, access, demo, onSignOut }: {
  client: AdminClient; access: Capabilities; demo: boolean; onSignOut: () => void
}) {
  const { t, zh, issueText } = useWorkspaceText()
  const initialHash = useMemo(() => parseHashRoute(typeof window !== 'undefined' ? window.location.hash : ''), [])
  const [view, setView] = useState<WorkspaceView>(initialHash.view)
  const [initialGroup, setInitialGroup] = useState(initialHash.releaseGroup ?? '')
  const [logsFilter, setLogsFilter] = useState<LogsHashFilter | undefined>(initialHash.logsFilter)
  const [namespace, setNamespace] = useState(
    () => initialHash.logsFilter?.namespace ?? (initialHash.name ? '' : initialHash.namespace ?? ''),
  )
  const statusAccess = access.features['status.read']
  const statusGroup = statusAccess?.allReleaseGroups ? undefined : initialGroup ||
    (statusAccess?.releaseGroups?.length === 1 ? statusAccess.releaseGroups[0] : undefined)
  const statusCard = useAdminCard(useCallback(() => client.getStatus(statusGroup), [client, statusGroup]),
    !statusAccess?.allReleaseGroups && !statusGroup ? denied : scopedReadIssue(access, 'status.read', undefined, statusGroup))
  const inventory = useAdminCard(useCallback(async () => {
    const result = await client.getSnapshot()
    if (!result?.resources || typeof result.resources !== 'object') throw new Error('Invalid snapshot')
    const visible = Object.entries(result.resources).map(([kind, rows]) => [
      kind, Array.isArray(rows) ? rows.filter(row => row?.meta?.namespace &&
        client.canReadScoped(`${kind}.read`, row.meta.namespace, row.spec?.releaseGroup)) : [],
    ])
    return readSnapshot(Object.fromEntries(visible))
  }, [client]), scopedReadIssue(access, 'snapshot.read'))
  const catalog = useAdminCard(useCallback(() => client.listBuiltinPlugins(), [client]), scopedReadIssue(access, 'catalog.read'))
  const snapshot = useMemo(() => inventory.value ?? readSnapshot({}), [inventory.value])
  const resources = useMemo(() => listSnapshotResources(snapshot), [snapshot])
  const [inspection, setInspection] = useState<{ resource: ListedResource; detail?: Detail; error?: string }>()
  const inspectionId = useRef(0)
  const status: Status = useMemo(() => statusCard.value ?? {}, [statusCard.value])
  const builtinPlugins = catalog.value ?? []
  const catalogLocked = !builtinPlugins.length
  const catalogIssue = catalog.issue ?? (catalog.value && catalogLocked ? emptyCatalog : undefined)
  const canProbe = client.can('diagnostics.probe')
  const canSync = client.can('routes.write') && client.can('routes.read')
  const completeInventory = Boolean(inventory.value) && Object.values(nouns).every((noun) => client.can(`${noun}.read`))
  const setupActions = [...Object.values(nouns).map(noun => `${noun}.read`),
    'diagnostics.probe', 'routes.write', 'entries.write', 'pools.write', 'credentials.write']
  const setupIssues = setupActions.map(action => actionIssue(access, action)).filter(Boolean)
  const canSetup = !catalogLocked && Boolean(inventory.value) && !setupIssues.length
  function setupHint() {
    if (setupIssues.includes(expired)) return issueText(expired)
    if (setupIssues.includes(denied)) return t('workspace.setupGrants')
    if (setupIssues.length) return t('workspace.setupUnsupported')
    if (catalogIssue) return t('workspace.setupCatalog')
    if (inventory.issue) return t('workspace.setupInventory')
    return t('workspace.setupData')
  }
  const canReadKeys = client.can('callerKeys.read')
  const canReadHistory = client.canReadScoped('releases.read', undefined, initialGroup)
  const canPreview = client.can('releases.preview')
  const canPublish = client.can('releases.create')
  const [release, setRelease] = useState<Release | null>(null)
  const [deleteTarget, setDeleteTarget] = useState<ListedResource | null>(null)
  const [banner, setBanner] = useState<string | null>(null)
  const [refreshing, setRefreshing] = useState(false)
  const refreshId = useRef(0)
  const [deleting, setDeleting] = useState(false)
  const [deleteError, setDeleteError] = useState<string | null>(null)
  const [unpublishedEdits, setUnpublishedEdits] = useState(false)
  const [policyWizard, setPolicyWizard] = useState(false)
  const [navCollapsed, setNavCollapsed] = useState(false)
  const [playgroundRow, setPlaygroundRow] = useState<ModelRow>()
  const [revocationPrefill, setRevocationPrefill] = useState<string | undefined>()
  useLayoutEffect(() => {
    if (inventory.issue !== denied) return
    inspectionId.current++
    setInspection(undefined)
    setPolicyWizard(false)
    setDeleteTarget(null)
  }, [inventory.issue])
  const page = pageCopy[view]
  const groupNames = useMemo(() => getReleaseGroups(status).map((group) => group.releaseGroup), [status])
  const counts = useMemo(() => Object.fromEntries(
    (Object.keys(resourceKindLabels) as ResourceKind[]).map((kind) => [
      kind,
      kind === 'plugin'
        ? resources.filter((resource) => resource.kind === kind).length + builtinPlugins.length
        : resources.filter((resource) => resource.kind === kind).length,
    ]),
  ) as Record<ResourceKind, number>, [resources, builtinPlugins.length])

  function syncHash(next: HashRoute, push = false) {
    if (typeof window === 'undefined') return
    const encoded = formatCanonicalHashRoute(next)
    if (window.location.hash !== encoded) {
      if (push) window.history.pushState(null, '', encoded)
      else window.history.replaceState(null, '', encoded)
    }
  }

  function openView(next: WorkspaceView, nextLogsFilter?: LogsHashFilter) {
    setView(next)
    setInitialGroup('')
    setBanner(null)
    const filter: LogsHashFilter | undefined = next === 'logs'
      ? { ...(namespace ? { namespace } : {}), ...nextLogsFilter }
      : undefined
    if (next === 'logs') setLogsFilter(filter && Object.keys(filter).length ? filter : undefined)
    else setLogsFilter(undefined)
    syncHash({
      view: next,
      namespace: next === 'logs' ? undefined : (namespace || undefined),
      logsFilter: filter,
    })
    if (inspection && inspection.resource.kind !== next) {
      inspectionId.current++
      setInspection(undefined)
    }
  }

  /** Shared namespace context, mirrored into the hash between Overview and Logs. */
  function updateNamespace(value: string) {
    const next = value.trim()
    setNamespace(next)
    syncHash({ view, namespace: next || undefined })
  }

  async function refreshResources() {
    const id = ++refreshId.current
    void statusCard.retry?.()
    void catalog.retry?.()
    const refreshed = await inventory.retry?.()
    if (id === refreshId.current && refreshed === false) throw new Error('Inventory unavailable')
  }

  async function refreshInventory() {
    setRefreshing(true)
    setBanner(null)
    try {
      await refreshResources()
      setBanner(t('workspace.refreshed'))
    } catch (err) {
      setBanner(queryFailure(err))
    } finally {
      setRefreshing(false)
    }
  }

  async function refreshAfterWrite() {
    try {
      await refreshResources()
    } catch {
      setBanner(t('workspace.stale'))
    }
  }

  async function createResource(resource: NewResource) {
    const { namespace, name, kind } = resource
    if (catalogLocked && kind !== 'credential') throw new Error(t('workspace.needCatalog'))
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
    setBanner(zh ? `已保存草稿 ${namespace}/${name}，发布后生效。` : `${resourceKindLabels[kind]} ${namespace}/${name} saved as a draft. It is not live until you publish.`)
    await refreshAfterWrite()
  }

  /** Batch model sync: PUT with If-Match on existing revisions, drafts until Publish. */
  async function syncModels(drafts: ModelSyncDraft[]) {
    if (catalogLocked) throw new Error(t('workspace.needSync'))
    const completed: string[] = []
    try {
      for (const draft of drafts) {
        // Never refresh If-Match here. The dialog pins the reviewed revision.
        await client.putRoute(draft.namespace, draft.entryId, draft.routeKey, draft.spec, draft.ifMatch)
        completed.push(`${draft.namespace}/${draft.routeKey}`)
        setUnpublishedEdits(true)
      }
    } catch (error) {
      if (completed.length) {
        void inventory.refresh()
        throw new Error(zh ? `已写入草稿 ${completed.join('、')}。同步已停止。${issueText(queryFailure(error))}` : `Drafts written: ${completed.join(', ')}. Sync stopped. ${queryFailure(error)}`)
      }
      throw error
    }
    setBanner(zh ? `已同步 ${drafts.length} 条路由草稿，发布后生效。` : `Wrote ${drafts.length} route draft(s) from upstream model sync. They are not live until you publish.`)
    await refreshAfterWrite()
  }

  async function refreshGroupStatus() {
    await statusCard.retry?.()
  }

  const selectResource = useCallback(async (resource: ListedResource) => {
    const { kind, meta: { namespace, name } } = resource
    if (kind === 'plugin' || !client.can(`${nouns[kind]}.read`, namespace)) return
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
        setInspection({ resource, error: queryFailure(err) })
      }
    }
  }, [client, snapshot.routes])

  // Restore deep-linked resource from URL hash once on mount, and follow hashchange.
  const restoredHashRef = useRef(false)
  useEffect(() => {
    if (restoredHashRef.current || !inventory.value) return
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
  }, [initialHash, inventory.value, resources, selectResource])

  useEffect(() => {
    if (typeof window === 'undefined') return
    function onHashChange() {
      const parsed = parseHashRoute(window.location.hash)
      setView(parsed.view)
      setInitialGroup(parsed.releaseGroup ?? '')
      setLogsFilter(parsed.logsFilter)
      setNamespace(parsed.logsFilter?.namespace ?? (parsed.name ? '' : parsed.namespace ?? ''))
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
      const encoded = formatHashRoute({
        view,
        namespace: view === 'logs' ? undefined : (namespace || undefined),
        logsFilter: view === 'logs' ? logsFilter : undefined,
      })
      if (window.location.hash !== encoded) {
        window.history.replaceState(null, '', encoded)
      }
    }
  }, [view, logsFilter, namespace])

  function requestDelete(resource: ListedResource) {
    setDeleteError(null)
    setDeleteTarget(resource)
  }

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
        if (!listed) throw new Error(t('workspace.routeMissing'))
        await client.deleteRoute(r.meta.namespace, listed.entryId, r.meta.name, r.meta.revision)
      }
      setDeleteTarget(null)
      if (inspection && resourceKey(inspection.resource) === resourceKey(r)) {
        closeInspector()
      }
      try {
        await refreshResources()
        setUnpublishedEdits(true)
        setBanner(zh ? `已从草稿中删除 ${r.meta.namespace}/${r.meta.name}，发布后生效。` : `Deleted ${r.kind} ${r.meta.namespace}/${r.meta.name}. The deletion is a draft until you publish.`)
      } catch {
        setBanner(t('workspace.removedStale'))
      }
    } catch (err) {
      setDeleteError(err instanceof Error ? err.message : t('workspace.deleteFailed'))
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
  const playgroundEntry = playgroundRow && snapshot.entries.find(entry => entry.meta.namespace === playgroundRow.namespace &&
    entry.meta.name === playgroundRow.entryId && entry.meta.revision === playgroundRow.entryRevision)
  const playgroundRoute = playgroundEntry && snapshot.routes.find(route => route.meta.namespace === playgroundEntry.meta.namespace &&
    route.meta.name === playgroundRow?.routeName && route.meta.revision === playgroundRow.revision)
  const playgroundModel = playgroundRoute ? playgroundRow?.model : undefined
  const playgroundRoutes = useMemo<PlaygroundModelRoute[]>(() => snapshot.routes
    .map(route => ({ route, model: route.spec.model ?? route.spec.routeKey ?? route.meta.name }))
    .filter(({ route, model }) => model !== playgroundModel || route === playgroundRoute)
    .map(({ model, route }) => ({ model, operationId: route.spec.operationId })),
  [snapshot.routes, playgroundModel, playgroundRoute])
  const deleteReferences = useMemo(() => deleteTarget
    ? findResourceReferences(deleteTarget, { resources, pools: snapshot.pools, routes: snapshot.routes })
    : [], [deleteTarget, resources, snapshot.pools, snapshot.routes])
  const revocationVersionOptions = useMemo(() => {
    const options = new Set<string>()
    for (const credential of snapshot.credentials) {
      for (const version of credential.versions ?? []) {
        options.add(`${credential.meta.namespace}/${credential.meta.name}@${version.version}`)
      }
    }
    for (const plugin of snapshot.plugins) {
      options.add(`${plugin.meta.namespace}/${plugin.meta.name}@${plugin.spec?.version ?? ''}`)
    }
    return [...options].sort()
  }, [snapshot.credentials, snapshot.plugins])
  const dataBaseUrl = defaultDataBaseUrl()
  const releasesView = view === 'publish' || view === 'releases'
  const releaseTab: PublishTab = view === 'releases' ? 'history' : 'publish'
  const childRoutes: EntryRouteSummary[] = detail?.kind === 'entry'
    ? snapshot.routes
      .filter((route) => route.meta.namespace === detail.value.meta.namespace && route.entryId === detail.value.meta.name)
      .map((route) => ({
        namespace: route.meta.namespace,
        name: route.meta.name,
        entryId: route.entryId,
        model: route.spec?.model,
        revision: route.meta.revision,
      }))
    : []

  function addRouteForEntry(entryId: string) {
    openView('route')
    setBanner(zh ? `请在模型路由页为入口 ${entryId} 创建路由，发布后生效。` : `Create a route under entry ${entryId} on the Model routes page; the draft is not live until published.`)
  }

  function editEntryRoute(route: EntryRouteSummary) {
    const match = resources.find((item) =>
      item.kind === 'route' && item.meta.namespace === route.namespace && item.meta.name === route.name)
    if (match) void selectResource(match)
  }

  const [pluginSelection, setPluginSelection] = useState<BuiltinPluginInfo>()
  const pluginGrant = access.features['plugins.read']
  function canMountPlugin(plugin: BuiltinPluginInfo) {
    const target = mountView(plugin)
    return isResourceView(target) && target !== 'plugin' && client.can(`${nouns[target]}.read`)
  }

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
    setBanner(zh ? `已删除调用方密钥 ${namespace}/${name}，访问权限已立即撤销。` : `Deleted caller API key ${namespace}/${name}. Access was revoked immediately.`)
  }

  return (
    <div className={`min-h-dvh lg:grid ${navCollapsed ? 'lg:grid-cols-[4.5rem_minmax(0,1fr)]' : 'lg:grid-cols-[16.5rem_minmax(0,1fr)]'}`}>
      <SideNav
        view={view}
        counts={completeInventory ? counts : undefined}
        catalogCount={catalog.value?.length}
        callerKeyCount={canReadKeys ? inventory.value?.callerKeys.length : undefined}
        unpublished={unpublishedEdits}
        demo={demo}
        collapsed={navCollapsed}
        onToggleCollapsed={() => setNavCollapsed((current) => !current)}
        onOpen={openView}
        onSignOut={onSignOut}
      />
      <div id="workspace-content" tabIndex={-1} className="min-w-0 outline-none">
      <header className="border-b border-slate-200 bg-white px-4 py-5 sm:px-7">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="min-w-0 max-w-3xl">
            <h1 className="text-2xl font-semibold tracking-tight text-slate-950">{t(page.title)}</h1>
            <p className="muted mt-1">{t(page.description)}</p>
          </div>
          <div className="flex flex-wrap items-center gap-2" data-testid="page-header-actions">
            {view === 'overview' ? (
              <div className="grid max-w-sm gap-1 sm:justify-items-end">
                <button
                  type="button"
                  className="btn btn-primary"
                  aria-describedby={canSetup ? undefined : 'setup-unavailable'}
                  disabled={!canSetup}
                  data-testid="header-quick-setup-wizard"
                  onClick={() => setPolicyWizard(true)}
                >
                  <WandSparkles size={16} aria-hidden="true" /> {t('action.quickSetupWizard')}
                </button>
                {!canSetup && <p className="hint sm:text-right" id="setup-unavailable">{setupHint()}</p>}
              </div>
            ) : null}
            {releasesView ? (
              <div className="flex flex-wrap gap-4" aria-label={t('workspace.tabs')}>
                <button
                  type="button"
                  className={`-mb-px border-b-2 px-1 pb-2 text-sm font-semibold ${view === 'publish' ? 'border-accent text-accent' : 'border-transparent text-slate-500'}`}
                  data-testid="header-tab-publish"
                  aria-pressed={view === 'publish'}
                  onClick={() => openView('publish')}
                >
                  {t('action.draftsPublish')}
                </button>
                <button
                  type="button"
                  className={`-mb-px border-b-2 px-1 pb-2 text-sm font-semibold ${view === 'releases' ? 'border-accent text-accent' : 'border-transparent text-slate-500'}`}
                  data-testid="header-tab-history"
                  aria-pressed={view === 'releases'}
                  onClick={() => openView('releases')}
                >
                  {t('action.historyRollback')}
                </button>
              </div>
            ) : null}
          </div>
        </div>
        <details className="mt-3 text-sm text-slate-700">
          <summary className="w-fit cursor-pointer font-medium text-accent">{t('help.title')}</summary>
          <div className="mt-2 max-w-3xl space-y-2 rounded-lg bg-slate-50 p-3">
            <p>{t('help.guide')}</p>
            <p>{t('help.scope')}</p>
            <p>{t('help.access')}</p>
          </div>
        </details>
      </header>

      <main className="mx-auto max-w-[1100px] space-y-5 px-4 py-6 sm:px-7">
        {[
          { label: t('workspace.status'), card: statusCard, visible: view === 'overview' || releasesView },
          { label: t('workspace.config'), card: inventory, visible: view !== 'logs' && view !== 'plugins' },
          { label: t('workspace.catalog'), card: catalog, visible: ['overview', 'plugins', 'plugin', 'entry', 'pool', 'route'].includes(view) },
        ].map(({ label, card, visible }) => {
          const issue = card === catalog ? catalogIssue : card.issue
          if (!visible || (!issue && !card.loading)) return null
          return <section className="panel panel-body flex flex-wrap items-center justify-between gap-3" key={label} role="status">
            <span>{label} · {issue ? issueText(issue) : t('workspace.check')} {card === catalog && t('workspace.readonly')}</span>
            {issue && card.retry && <button className="btn" onClick={() => void card.refresh()}>{t('workspace.retry')} {label.toLowerCase()}</button>}
          </section>
        })}
        {banner ? <p className="banner" role="status">{issueText(banner)}</p> : null}

        {view === 'caller-keys' && (!canReadKeys || (!inventory.loading && !inventory.value)) && (
          access.features['telemetry.callerKeyStats']
            ? <SubjectUsage key={JSON.stringify([namespace, initialGroup])} client={client} namespace={namespace} releaseGroup={initialGroup} />
            : <p role="status">{issueText(denied)}</p>
        )}
        {view === 'caller-keys' && canReadKeys && inventory.value ? (
          <CallerKeysPanel
            key={JSON.stringify([namespace, initialGroup])}
            initialNamespace={namespace}
            initialGroup={initialGroup}
            client={client}
            canWrite={client.can('callerKeys.write')}
            canDelete={client.can('callerKeys.delete')}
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

        {view === 'overview' ? (
          <OverviewPage
            key={initialGroup}
            initialGroup={initialGroup}
            client={client}
            resources={resources}
            inventoryKnown={completeInventory}
            statusKnown={Boolean(statusCard.value)}
            status={status}
            onOpenView={openView}
            onWizard={canSetup ? () => setPolicyWizard(true) : undefined}
            namespace={namespace}
            onNamespaceChange={updateNamespace}
          />
        ) : null}

        {view === 'logs' && <ExecutionEvidence key={JSON.stringify(logsFilter)} client={client} access={access} initial={logsFilter ?? { namespace }} />}
        {view === 'logs' ? (
          <LogsPage
            client={client}
            namespace={namespace}
            initialFilter={logsFilter}
            onApplyFilters={(filter) => {
              setNamespace(filter.namespace ?? '')
              setLogsFilter(filter)
              syncHash({ view, logsFilter: filter }, true)
            }}
          />
        ) : null}

        {view === 'models' && inventory.value ? (
          <ModelsHubPage client={client}
            entries={snapshot.entries}
            routes={snapshot.routes}
            status={status}
            dataBaseUrl={dataBaseUrl}
            initialModel={playgroundModel}
            onOpenPlayground={client.can('diagnostics.explain') ? row => { setPlaygroundRow(row); openView('explain') } : undefined}
          />
        ) : null}

        {view === 'plugin' && <PluginDeclarations client={client} versions={snapshot.plugins} catalog={builtinPlugins}
          selected={pluginSelection} refresh={refreshAfterWrite} canMount={canMountPlugin}
          previewReady={canPreview && completeInventory && Boolean(statusCard.value)}
          namespaces={pluginGrant?.allNamespaces ? resources.map(row => row.meta.namespace) : pluginGrant?.namespaces}
          groups={pluginGrant?.allReleaseGroups ? groupNames : pluginGrant?.releaseGroups}
          currentNamespace={namespace} />}
        {view === 'plugins' ? (
          <PluginCenterPage
            plugins={builtinPlugins}
            registeredCount={resources.filter((resource) => resource.kind === 'plugin').length}
            onOpenView={openView}
            canRead={client.canReadScoped('plugins.read')}
            canMount={canMountPlugin}
            onSelect={plugin => { setPluginSelection(plugin); openView('plugin') }}
          />
        ) : null}

        {view === 'revocations' && client.can('revocations.read') ? (
          <RevocationsPage
            client={client}
            status={status}
            versionOptions={revocationVersionOptions}
            initialVersionId={revocationPrefill}
            onCreateFromCredential={(versionId) => setRevocationPrefill(versionId)}
          />
        ) : null}

        {isResourceView(view) && view !== 'plugin' && !client.can(`${nouns[view]}.read`) && <p role="status">{issueText(denied)}</p>}
        {isResourceView(view) && client.can(`${nouns[view]}.read`) && (inventory.value || inspection) ? (
          <ResourceWorkspace
            catalogLocked={catalogLocked}
            canWrite={client.can(`${nouns[view]}.write`)}
            canSync={canSync}
            canDelete={client.can(`${nouns[view]}.delete`)}
            view={view}
            resources={resources}
            builtinPlugins={builtinPlugins}
            status={status}
            client={canProbe ? client : undefined}
            pools={snapshot.pools}
            routes={snapshot.routes}
            onProbeUpstream={canProbe ? (ns, request) => client.probeUpstream(ns, request) : undefined}
            onSyncModels={catalogLocked || !canSync ? undefined : syncModels}
            selectedKey={inspectingThisView && inspection ? resourceKey(inspection.resource) : undefined}
            selectedResource={inspectingThisView ? inspection?.resource : undefined}
            refreshing={refreshing}
            onRefresh={() => void refreshInventory()}
            onCreate={createResource}
            onSelect={(resource) => void selectResource(resource)}
            onCloseInspector={closeInspector}
            onDeleteRequest={requestDelete}
            onDeleteRequestWithReferences={(resource) => requestDelete(resource)}
            onOpenView={openView}
            loading={Boolean(inspectingThisView && !detail && !inspection?.error)}
            error={inspectingThisView && inspection?.error ? issueText(inspection.error) : undefined}
          >
            {detail?.kind === 'entry' ? (
              <EntryForm
                key={`${detail.value.meta.namespace}/${detail.value.meta.name}`}
                entry={detail.value}
                disabled={catalogLocked || refreshing || !inventory.value || !client.can(`${nouns[detail.kind]}.write`, detail.value.meta.namespace)}
                builtinPlugins={builtinPlugins}
                groups={getReleaseGroups(status).map((group) => group.releaseGroup)}
                routes={childRoutes}
                onAddRoute={catalogLocked || !canSync ? undefined : addRouteForEntry}
                onEditRoute={editEntryRoute}
                onOpenView={openView}
                onSave={(spec, revision) => saveEntry(detail.value, spec, revision)}
              />
            ) : null}
            {detail?.kind === 'pool' ? (
              <PoolForm
                key={`${detail.value.meta.namespace}/${detail.value.meta.name}`}
                pool={detail.value}
                credentials={namesInNamespace(resources, 'credential', detail.value.meta.namespace)}
                disabled={catalogLocked || refreshing || !inventory.value || !client.can(`${nouns[detail.kind]}.write`, detail.value.meta.namespace)}
                builtinPlugins={builtinPlugins}
                onSave={(spec, revision) => savePool(detail.value, spec, revision)}
                onProbeUpstream={canProbe ? (poolName) => client.probeUpstream(detail.value.meta.namespace, { poolName }) : undefined}
              />
            ) : null}
            {detail?.kind === 'route' ? (
              <RouteForm
                key={`${detail.value.meta.namespace}/${detail.value.entryId}/${detail.value.meta.name}`}
                route={detail.value}
                pools={namesInNamespace(resources, 'pool', detail.value.meta.namespace)}
                entries={namesInNamespace(resources, 'entry', detail.value.meta.namespace)}
                disabled={catalogLocked || refreshing || !inventory.value || !client.can(`${nouns[detail.kind]}.write`, detail.value.meta.namespace)}
                builtinPlugins={builtinPlugins}
                onEntryChange={(entryId) => setBanner(
                  zh ? `请在目标入口 ${entryId} 下新建路由，然后删除原草稿。` : `Routes are owned by an entry path. To move this route under ${entryId}, create the route there and delete the old draft.`,
                )}
                onSave={(spec, revision) => saveRoute(detail.value, spec, revision)}
              />
            ) : null}
            {detail?.kind === 'credential' ? (
              <CredentialForm
                key={`${detail.value.meta.namespace}/${detail.value.meta.name}`}
                disabled={!client.can('credentials.write', detail.value.meta.namespace)}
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

        {((view === 'publish' && (!canPreview || (inventory.value && !completeInventory))) || (view === 'releases' && !canReadHistory) ||
          (view === 'revocations' && !client.can('revocations.read')) ||
          (view === 'explain' && !client.can('diagnostics.explain'))) && <p role="status">{issueText(denied)}</p>}
        {releasesView && ((view === 'publish' && canPreview && completeInventory && statusCard.value) ||
          (view === 'releases' && canReadHistory)) ? (
          <PublishPanel
            status={status}
            release={release}
            client={client}
            activeTab={releaseTab}
            onTabChange={(tab) => openView(tab === 'history' ? 'releases' : 'publish')}
            historyTab={
              <ReleasesHistoryPage key={initialGroup} initialGroup={initialGroup}
                client={client}
                status={status}
                currentSelections={completeInventory ? (releaseGroup) => releaseSelections(snapshot, releaseGroup) : undefined}
              />
            }
            publishAllowed={canPublish}
            previewOnly={(group) => hasExplicitSelect(snapshot, group)}
            buildSelections={(releaseGroup) => releaseSelections(snapshot, releaseGroup)}
            onPreview={(input) => client.previewRelease(input)}
            unpublishedEdits={unpublishedEdits}
            onOpenView={(next) => openView(next)}
            onPublish={async (input) => {
              const created = await client.createRelease(input)
              setRelease(created)
              setUnpublishedEdits(false)
              await refreshGroupStatus()
              return created
            }}
            onRefreshRelease={async (id) => {
              if (!canReadHistory) throw new Error(issueText(denied))
              const next = await client.getRelease(id)
              setRelease(next)
              await refreshGroupStatus()
              return next
            }}
          />
        ) : null}

        {view === 'explain' && client.can('diagnostics.explain') ? (
          <ExplainPanel
            entries={snapshot.entries.map((entry) => ({ namespace: entry.meta.namespace, name: entry.meta.name }))}
            models={snapshot.routes.map((route) => route.spec?.model).filter((model): model is string => Boolean(model))}
            modelRoutes={playgroundRoutes}
            initialModel={playgroundModel}
            dataBaseUrl={playgroundModel && playgroundRow ? entryAddress(dataBaseUrl, playgroundRow) ?? dataBaseUrl : dataBaseUrl}
            onExplain={(input) => client.explain(input)}
          />
        ) : null}
      </main>
      </div>

      {policyWizard && canSetup ? (
        <QuickSetupWizard
          resources={resources}
          groups={groupNames}
          builtinPlugins={builtinPlugins}
          client={client}
          onClose={() => setPolicyWizard(false)}
          onGoPublish={() => openView('publish')}
          onCreate={async (resource) => {
            await createResource(resource)
          }}
          onUnpublished={() => setUnpublishedEdits(true)}
          onRefreshInventory={refreshResources}
        />
      ) : null}

      <DeleteConfirm
        open={Boolean(deleteTarget)}
        resourceName={deleteTarget ? `${deleteTarget.meta.namespace}/${deleteTarget.meta.name}` : ''}
        source={deleteTarget?.meta.source}
        busy={deleting}
        error={deleteError}
        references={deleteReferences}
        onCancel={() => setDeleteTarget(null)}
        onConfirm={() => void confirmDelete()}
      />
    </div>
  )
}
