import { useMemo, useRef, useState } from 'react'
import { ChevronRight, Layers3, LogOut, Route, Send, Waypoints } from 'lucide-react'
import { AdminClient, AdminAPIError } from './api/client'
import {
  createAdminFixtureFetch,
  createDefaultFixtureState,
  type FixtureState,
} from './api/fixture'
import type {
  BackendPool,
  Credential,
  Entry,
  EntrySpec,
  ListedResource,
  Release,
  Status,
} from './api/types'
import { CredentialForm } from './components/CredentialForm'
import { DeleteConfirm } from './components/DeleteConfirm'
import { EntryForm } from './components/EntryForm'
import { ExplainPanel } from './components/ExplainPanel'
import { PublishPanel } from './components/PublishPanel'
import { ResourceWorkspace } from './components/ResourceWorkspace'
import { SignIn } from './components/SignIn'
import { isUnauthorized } from './lib/conflicts'
import type { NewResource } from './lib/createResource'
import { resourceKey, resourceKindLabels } from './lib/resourceKey'
import { SessionTokenStore, assertNoSecretPersistence } from './lib/secrets'
import { listSnapshotResources, readSnapshot, releaseSelections } from './lib/snapshot'

const pages = [
  { id: 'resources', label: 'Resources', icon: Layers3, title: 'Gateway resources', description: 'Browse gateway configuration and inspect individual declarations.' },
  { id: 'publish', label: 'Publish', icon: Send, title: 'Publish a release', description: 'Preview declaration changes, publish a versioned plan, and track member apply status.' },
  { id: 'explain', label: 'Explain', icon: Waypoints, title: 'Explain a route', description: 'Check how the active plan would route a request without sending inference traffic.' },
] as const

type Tab = (typeof pages)[number]['id']

async function loadWorkspace(client: AdminClient) {
  const status = await client.getStatus()
  const snapshot = await client.getSnapshot()
  return { status, snapshot: readSnapshot(snapshot.resources) }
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

  async function signIn(token: string) {
    try {
      assertNoSecretPersistence(localStorage)
      assertNoSecretPersistence(sessionStorage)
      tokenStore.set(token)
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

function AdminWorkspace({ client, initial, demo, onSignOut }: {
  client: AdminClient
  initial: Workspace
  demo: boolean
  onSignOut: () => void
}) {
  const [tab, setTab] = useState<Tab>('resources')
  const [snapshot, setSnapshot] = useState(initial.snapshot)
  const resources = useMemo(() => listSnapshotResources(snapshot), [snapshot])
  const [inspection, setInspection] = useState<{ resource: ListedResource; detail?: Detail; error?: string }>()
  const inspectionId = useRef(0)
  const [status, setStatus] = useState<Status>(initial.status)
  const [release, setRelease] = useState<Release | null>(null)
  const [deleteTarget, setDeleteTarget] = useState<ListedResource | null>(null)
  const [banner, setBanner] = useState<string | null>(null)
  const [refreshing, setRefreshing] = useState(false)
  const refreshId = useRef(0)
  const [deleting, setDeleting] = useState(false)
  const [deleteError, setDeleteError] = useState<string | null>(null)
  const page = pages.find((item) => item.id === tab) ?? pages[0]

  async function refreshResources() {
    const id = ++refreshId.current
    const refreshed = await loadWorkspace(client)
    if (id !== refreshId.current) return
    setStatus(refreshed.status)
    setSnapshot(refreshed.snapshot)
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
    setBanner(`${resourceKindLabels[kind]} ${namespace}/${name} created. No release was published.`)
    await refreshAfterWrite()
  }

  async function refreshGroupStatus() {
    try {
      setStatus(await client.getStatus())
    } catch {
      setBanner('Release group status could not be refreshed.')
    }
  }

  async function selectResource(resource: ListedResource) {
    const { kind, meta: { namespace, name } } = resource
    if (kind === 'route' || kind === 'plugin') return
    const id = ++inspectionId.current
    setInspection({ resource })
    setBanner(null)
    try {
      const detail: Detail = kind === 'entry' ? { kind, value: await client.getEntry(namespace, name) }
        : kind === 'pool' ? { kind, value: await client.getPool(namespace, name) }
        : { kind, value: await client.getCredential(namespace, name) }
      if (id === inspectionId.current) setInspection({ resource, detail })
    } catch (err) {
      if (id === inspectionId.current) {
        setInspection({ resource, error: err instanceof Error ? err.message : 'Unable to load resource.' })
      }
    }
  }

  async function saveEntry(entry: Entry, spec: EntrySpec, ifMatch: string): Promise<Entry> {
    const saved = await client.putEntry(entry.meta.namespace, entry.meta.name, spec, ifMatch)
    await refreshAfterWrite()
    return saved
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
      }
      setDeleteTarget(null)
      if (inspection && resourceKey(inspection.resource) === resourceKey(r)) {
        inspectionId.current++
        setInspection(undefined)
      }
      try {
        await refreshResources()
        setBanner(`Deleted ${r.kind} ${r.meta.namespace}/${r.meta.name}`)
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
  return (
    <div className="min-h-dvh">
      <header className="bg-chrome text-white">
        <div className="mx-auto flex max-w-[1440px] flex-wrap items-center justify-between gap-x-6 gap-y-3 px-4 py-3 sm:px-7 lg:px-10">
          <div className="flex items-center gap-3">
            <span className="brand-mark"><Route size={20} aria-hidden="true" /></span>
            <div>
              <p className="font-semibold leading-tight tracking-tight">InferBraid</p>
              <p className="text-xs text-slate-400">{demo ? 'Demo workspace' : 'Admin console'}</p>
            </div>
          </div>
          <nav className="order-last flex w-full flex-wrap gap-1 border-t border-white/10 pt-2 sm:order-none sm:w-auto sm:border-0 sm:pt-0" aria-label="Primary">
            {pages.map(({ id, label, icon: Icon }) => (
              <button
                type="button"
                key={id}
                className="nav-item"
                aria-current={tab === id ? 'page' : undefined}
                onClick={() => { setTab(id); setBanner(null) }}
                data-testid={`tab-${id}`}
              >
                <Icon size={16} aria-hidden="true" /> {label}
              </button>
            ))}
          </nav>
          <button type="button" className="nav-item" onClick={onSignOut}>
            <LogOut size={15} aria-hidden="true" /> Sign out
          </button>
        </div>
      </header>

      <main className="mx-auto max-w-[1440px] space-y-6 px-4 py-7 sm:px-7 lg:px-10 lg:py-9">
        <div>
          <p className="mb-3 flex items-center gap-2 text-xs font-medium text-slate-500">
            Control plane <ChevronRight size={13} aria-hidden="true" /> <span className="text-accent">{page.label}</span>
          </p>
          <h1 className="text-3xl font-semibold tracking-tight text-slate-950 sm:text-4xl">{page.title}</h1>
          <p className="muted mt-2">{page.description}</p>
        </div>
        {banner ? <p className="banner" role="status">{banner}</p> : null}

        {tab === 'resources' ? (
          <ResourceWorkspace
            resources={resources}
            status={status}
            selectedKey={inspection ? resourceKey(inspection.resource) : undefined}
            refreshing={refreshing}
            onRefresh={() => void refreshInventory()}
            onCreate={createResource}
            onSelect={(resource) => void selectResource(resource)}
            onDeleteRequest={(resource) => { setDeleteError(null); setDeleteTarget(resource) }}
            loading={Boolean(inspection && !detail && !inspection.error)}
            error={inspection?.error}
          >
            {detail?.kind === 'entry' ? (
              <EntryForm entry={detail.value} onSave={(spec, revision) => saveEntry(detail.value, spec, revision)} />
            ) : null}
            {detail?.kind === 'pool' ? (
              <div className="stack" data-testid="pool-detail">
                <h3>Pool <code>{detail.value.meta.name}</code></h3>
                <p className="muted">If this pool is managed by Kubernetes, update its source resource to make lasting changes.</p>
                <pre tabIndex={0} aria-label="Pool configuration JSON">{JSON.stringify(detail.value.spec, null, 2)}</pre>
              </div>
            ) : null}
            {detail?.kind === 'credential' ? (
              <CredentialForm
                existing={detail.value}
                onSubmit={async (write) => {
                  const { namespace, name, revision } = detail.value.meta
                  const id = inspectionId.current
                  const saved = await client.putCredential(namespace, name, write, revision)
                  if (id === inspectionId.current) {
                    setInspection((current) => current && { ...current, detail: { kind: 'credential', value: saved } })
                  }
                  await refreshAfterWrite()
                }}
              />
            ) : null}
          </ResourceWorkspace>
        ) : null}

        {tab === 'publish' ? (
          <PublishPanel
            status={status}
            release={release}
            onPreview={async (input) =>
              client.previewRelease({
                ...input,
                selections: releaseSelections(snapshot, input.releaseGroup),
              })
            }
            onPublish={async (input) => {
              const created = await client.createRelease({
                ...input,
                selections: releaseSelections(snapshot, input.releaseGroup),
              })
              setRelease(created)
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

        {tab === 'explain' ? <ExplainPanel onExplain={(input) => client.explain(input)} /> : null}
      </main>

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
