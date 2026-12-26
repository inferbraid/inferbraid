import { useRef, useState } from 'react'
import {
  Menu, X,
  BookOpen, Boxes, History, KeyRound, KeySquare, Layers, LogOut, PanelLeftClose, PanelLeftOpen,
  Puzzle, Route, ScrollText, Send, Server, Shield, Waypoints,
} from 'lucide-react'
import type { ResourceKind } from '../api/types'
import { useT, type TranslationKey } from '../i18n'
import { ThemeAndLocaleBar } from './ThemeAndLocaleBar'

export type WorkspaceView =
  | 'overview'
  | 'logs'
  | 'models'
  | 'caller-keys'
  | ResourceKind
  | 'plugins'
  | 'publish'
  | 'releases'
  | 'revocations'
  | 'explain'

type NavItem = {
  id: string
  view: WorkspaceView
  icon: typeof Route
  labelKey: TranslationKey
  testId: string
  /** Resource kind whose count badge is shown (undefined = no count). */
  count?: ResourceKind
  /** Caller keys and plugin catalog use their own counters. */
  special?: 'callerKeys' | 'catalog' | 'drafts'
}

const groups: { labelKey: TranslationKey; items: NavItem[] }[] = [
  {
    labelKey: 'nav.group.observe',
    items: [
      { id: 'overview', view: 'overview', icon: BookOpen, labelKey: 'nav.overview', testId: 'tab-resources' },
      { id: 'logs', view: 'logs', icon: ScrollText, labelKey: 'nav.logs', testId: 'tab-logs' },
    ],
  },
  {
    labelKey: 'nav.group.gateway',
    items: [
      { id: 'models', view: 'models', icon: Boxes, labelKey: 'nav.models', testId: 'tab-models' },
      { id: 'playground', view: 'explain', icon: Waypoints, labelKey: 'nav.playground', testId: 'tab-explain' },
      { id: 'caller-keys', view: 'caller-keys', icon: KeySquare, labelKey: 'nav.callerKeys', testId: 'tab-caller-keys', special: 'callerKeys' },
    ],
  },
  {
    // Declared in setup-dependency order: credential → pool → entry → route → plugins.
    labelKey: 'nav.group.configure',
    items: [
      { id: 'credential', view: 'credential', icon: KeyRound, labelKey: 'nav.credentials', testId: 'type-tab-credential', count: 'credential' },
      { id: 'pool', view: 'pool', icon: Server, labelKey: 'nav.pools', testId: 'type-tab-pool', count: 'pool' },
      { id: 'entry', view: 'entry', icon: Shield, labelKey: 'nav.entries', testId: 'type-tab-entry', count: 'entry' },
      { id: 'route', view: 'route', icon: Route, labelKey: 'nav.routes', testId: 'type-tab-route', count: 'route' },
      { id: 'plugin', view: 'plugins', icon: Puzzle, labelKey: 'nav.plugins', testId: 'tab-plugins', special: 'catalog' },
    ],
  },
  {
    labelKey: 'nav.group.operate',
    items: [
      { id: 'publish', view: 'publish', icon: Send, labelKey: 'nav.publish', testId: 'tab-publish', special: 'drafts' },
      { id: 'releases', view: 'releases', icon: History, labelKey: 'nav.history', testId: 'tab-releases' },
      { id: 'revocations', view: 'revocations', icon: Layers, labelKey: 'nav.revocations', testId: 'tab-revocations' },
    ],
  },
]

export function SideNav({
  view, counts, catalogCount, callerKeyCount, unpublished, demo, collapsed = false,
  onToggleCollapsed, onOpen, onSignOut,
}: {
  view: WorkspaceView
  counts?: Record<ResourceKind, number>
  catalogCount?: number
  callerKeyCount?: number
  unpublished: boolean
  demo: boolean
  collapsed?: boolean
  onToggleCollapsed?: () => void
  onOpen: (view: WorkspaceView) => void
  onSignOut: () => void
}) {
  const t = useT()
  const [menuOpen, setMenuOpen] = useState(false)
  const menuButton = useRef<HTMLButtonElement>(null)

  function closeMenu() {
    setMenuOpen(false)
    menuButton.current?.focus()
  }
  const labelClass = collapsed ? 'min-w-0 flex-1 truncate text-left lg:hidden' : 'min-w-0 flex-1 truncate text-left'
  const linkClass = `side-link${collapsed ? ' lg:justify-center lg:px-2' : ''}`

  return (
    <aside className="bg-chrome text-white lg:sticky lg:top-0 lg:flex lg:h-dvh lg:flex-col"
      onKeyDown={event => { if (menuOpen && event.key === 'Escape') closeMenu() }}>
      <a className="sr-only focus:not-sr-only focus:block focus:p-3" href="#workspace-content"
        onClick={event => {
          event.preventDefault()
          setMenuOpen(false)
          document.getElementById('workspace-content')?.focus()
        }}>{t('nav.skip')}</a>
      <div className="flex items-center justify-between gap-3 px-4 py-3">
        <div className="flex min-w-0 items-center gap-3">
          <img src="/inferbraid.svg" alt="" width={36} height={36} className="size-9 shrink-0" />
          <div className={`min-w-0 ${collapsed ? 'lg:hidden' : ''}`}>
            <p className="font-semibold leading-tight tracking-tight">InferBraid</p>
            <p className="truncate text-xs text-slate-400">{t(demo ? 'nav.demoWorkspace' : 'nav.adminConsole')}</p>
          </div>
        </div>
        <button ref={menuButton} type="button" className="side-link lg:hidden"
          aria-label={t(menuOpen ? 'nav.closeMenu' : 'nav.openMenu')}
          aria-controls="workspace-menu" aria-expanded={menuOpen}
          onClick={() => setMenuOpen(open => !open)}>
          {menuOpen ? <X size={20} aria-hidden="true" /> : <Menu size={20} aria-hidden="true" />}
        </button>
        {onToggleCollapsed ? (
          <button
            type="button"
            className="side-link hidden lg:inline-flex lg:w-auto"
            data-testid="toggle-side-nav"
            aria-label={t(collapsed ? 'nav.expand' : 'nav.collapse')}
            title={t(collapsed ? 'nav.expand' : 'nav.collapse')}
            aria-expanded={!collapsed}
            onClick={onToggleCollapsed}
          >
            {collapsed ? <PanelLeftOpen size={16} aria-hidden="true" /> : <PanelLeftClose size={16} aria-hidden="true" />}
          </button>
        ) : null}
      </div>
      <div id="workspace-menu" className={`${menuOpen ? 'flex' : 'hidden'} min-h-0 flex-1 flex-col lg:flex`}>
        <nav className="grid min-h-0 grid-cols-2 gap-1 overflow-y-auto px-3 pb-3 lg:flex lg:flex-1 lg:flex-col" aria-label={t('nav.primary')}>
          {groups.map((group) => (
            <div key={group.labelKey} className="contents">
              <p className={`side-label${collapsed ? ' lg:hidden' : ''}`}>{t(group.labelKey)}</p>
              {group.items.map((item) => {
                const active = view === item.view || (item.view === 'plugins' && view === 'plugin')
                const icon = <item.icon size={16} aria-hidden="true" />
                const label = t(item.labelKey)
                const count = item.special === 'callerKeys' ? callerKeyCount
                  : item.special === 'catalog' ? catalogCount
                    : item.count ? counts?.[item.count] : undefined
                return (
                  <button
                    type="button"
                    key={item.id}
                    className={linkClass}
                    aria-current={active ? 'page' : undefined}
                    aria-label={label}
                    title={label}
                    data-testid={item.testId}
                    onClick={() => {
                      onOpen(item.view)
                      if (menuOpen) {
                        setMenuOpen(false)
                        document.getElementById('workspace-content')?.focus()
                      }
                    }}
                  >
                    {icon}
                    <span className={labelClass}>{label}</span>
                    {item.special === 'callerKeys' && count !== undefined ? (
                      <span className="rounded-md bg-emerald-400/20 px-1.5 py-0.5 text-xs tabular-nums text-emerald-100" title={String(count)}>{count}</span>
                    ) : null}
                    {(item.special === 'catalog' || item.count) && count !== undefined ? (
                      <span className="rounded-md bg-white/10 px-1.5 py-0.5 text-xs tabular-nums text-slate-300" title={String(count)}>{count}</span>
                    ) : null}
                    {item.special === 'drafts' && unpublished ? (
                      <span className="rounded-md bg-amber-400/20 px-1.5 py-0.5 text-xs text-amber-100">{t('nav.drafts')}</span>
                    ) : null}
                  </button>
                )
              })}
            </div>
          ))}
        </nav>
        <div className="shrink-0 border-t border-white/10 px-3 py-2">
          <ThemeAndLocaleBar compact={collapsed} />
          <button type="button" className={linkClass} aria-label={t('nav.signOut')} title={t('nav.signOut')} onClick={onSignOut}>
            <LogOut size={15} aria-hidden="true" /> <span className={labelClass}>{t('nav.signOut')}</span>
          </button>
        </div>
      </div>
    </aside>
  )
}
