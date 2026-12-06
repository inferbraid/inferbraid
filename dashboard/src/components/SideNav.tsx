import { BookOpen, KeyRound, KeySquare, LogOut, Route, Send, Server, Shield, Waypoints, Puzzle } from 'lucide-react'
import type { ResourceKind } from '../api/types'
import { resourceKindLabels } from '../lib/resourceKey'

export type WorkspaceView = 'overview' | 'caller-keys' | ResourceKind | 'publish' | 'explain'

const configure: { id: ResourceKind; icon: typeof Route }[] = [
  { id: 'entry', icon: Shield },
  { id: 'route', icon: Route },
  { id: 'pool', icon: Server },
  { id: 'credential', icon: KeyRound },
  { id: 'plugin', icon: Puzzle },
]

export function SideNav({
  view, counts, callerKeyCount, unpublished, demo, onOpen, onSignOut,
}: {
  view: WorkspaceView
  counts: Record<ResourceKind, number>
  callerKeyCount: number
  unpublished: boolean
  demo: boolean
  onOpen: (view: WorkspaceView) => void
  onSignOut: () => void
}) {
  return (
    <aside className="bg-chrome text-white lg:sticky lg:top-0 lg:flex lg:h-dvh lg:flex-col">
      <div className="flex items-center justify-between gap-3 px-4 py-4">
        <div className="flex min-w-0 items-center gap-3">
          <img src="/inferbraid.svg" alt="" width={36} height={36} className="size-9 shrink-0" />
          <div className="min-w-0">
            <p className="font-semibold leading-tight tracking-tight">InferBraid</p>
            <p className="truncate text-xs text-slate-400">{demo ? 'Demo workspace' : 'Admin console'}</p>
          </div>
        </div>
      </div>
      <nav className="flex gap-1 overflow-x-auto px-3 pb-3 lg:flex-1 lg:flex-col lg:overflow-y-auto lg:px-3 lg:pb-4" aria-label="Primary">
        <p className="side-label">Start</p>
        <button type="button" className="side-link" aria-current={view === 'overview' ? 'page' : undefined} data-testid="tab-resources" onClick={() => onOpen('overview')}>
          <BookOpen size={16} aria-hidden="true" /> Overview
        </button>
        <p className="side-label">Access</p>
        <button
          type="button"
          className="side-link"
          aria-current={view === 'caller-keys' ? 'page' : undefined}
          data-testid="tab-caller-keys"
          onClick={() => onOpen('caller-keys')}
        >
          <KeySquare size={16} aria-hidden="true" />
          <span className="min-w-0 flex-1 truncate text-left">Caller API keys</span>
          <span className="rounded-md bg-emerald-400/20 px-1.5 py-0.5 text-xs tabular-nums text-emerald-100">{callerKeyCount}</span>
        </button>
        <p className="side-label">Configure</p>
        {configure.map(({ id, icon: Icon }) => (
          <button
            type="button"
            key={id}
            className="side-link"
            aria-current={view === id ? 'page' : undefined}
            data-testid={`type-tab-${id}`}
            onClick={() => onOpen(id)}
          >
            <Icon size={16} aria-hidden="true" />
            <span className="min-w-0 flex-1 truncate text-left">{resourceKindLabels[id]}</span>
            <span className="rounded-md bg-white/10 px-1.5 py-0.5 text-xs tabular-nums text-slate-300">{counts[id]}</span>
          </button>
        ))}
        <p className="side-label">Run</p>
        <button type="button" className="side-link" aria-current={view === 'publish' ? 'page' : undefined} data-testid="tab-publish" onClick={() => onOpen('publish')}>
          <Send size={16} aria-hidden="true" />
          <span className="min-w-0 flex-1 text-left">Publish</span>
          {unpublished ? <span className="rounded-md bg-amber-400/20 px-1.5 py-0.5 text-xs text-amber-100">Drafts</span> : null}
        </button>
        <button type="button" className="side-link" aria-current={view === 'explain' ? 'page' : undefined} data-testid="tab-explain" onClick={() => onOpen('explain')}>
          <Waypoints size={16} aria-hidden="true" /> Explain & try
        </button>
      </nav>
      <div className="border-t border-white/10 p-3">
        <button type="button" className="side-link" onClick={onSignOut}>
          <LogOut size={15} aria-hidden="true" /> Sign out
        </button>
      </div>
    </aside>
  )
}
