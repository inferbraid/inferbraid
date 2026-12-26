import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it } from 'vitest'
import type { ResourceKind } from '../api/types'
import { SideNav } from '../components/SideNav'
import { ThemeAndLocaleBar } from '../components/ThemeAndLocaleBar'
import { assertNoSecretPersistence } from '../lib/secrets'
import { LOCALE_STORAGE_KEY, LocaleProvider, THEME_STORAGE_KEY } from './index'

afterEach(() => {
  localStorage.clear()
  sessionStorage.clear()
  document.documentElement.removeAttribute('data-theme')
  document.documentElement.style.colorScheme = ''
})

function renderSideNav() {
  return render(
    <LocaleProvider>
      <SideNav
        view="overview"
        counts={{} as Record<ResourceKind, number>}
        catalogCount={0}
        callerKeyCount={0}
        unpublished={false}
        demo={false}
        onOpen={() => {}}
        onSignOut={() => {}}
      />
    </LocaleProvider>,
  )
}

describe('dashboard locale and theme preferences', () => {
  it('switches the four sidebar groups between English and Simplified Chinese', async () => {
    const user = userEvent.setup()
    renderSideNav()

    expect(screen.getByText('Observe')).toBeInTheDocument()
    expect(screen.getByText('Gateway')).toBeInTheDocument()
    expect(screen.getByText('Configure')).toBeInTheDocument()
    expect(screen.getByText('Operate')).toBeInTheDocument()

    await user.click(screen.getByTestId('locale-zh-CN'))
    expect(document.documentElement.lang).toBe('zh-CN')
    expect(await screen.findByText('观测')).toBeInTheDocument()
    expect(screen.getByText('接入与路由')).toBeInTheDocument()
    expect(screen.getByText('声明式配置')).toBeInTheDocument()
    expect(screen.getByText('发布与治理')).toBeInTheDocument()
    expect(screen.queryByText('Observe')).not.toBeInTheDocument()
    expect(localStorage.getItem(LOCALE_STORAGE_KEY)).toBe('zh-CN')

    await user.click(screen.getByTestId('locale-en'))
    expect(document.documentElement.lang).toBe('en')
    expect(await screen.findByText('Observe')).toBeInTheDocument()
    expect(localStorage.getItem(LOCALE_STORAGE_KEY)).toBe('en')
  })

  it('opens the compact menu, restores focus with Escape and closes on navigation', async () => {
    const user = userEvent.setup()
    renderSideNav()
    const menu = screen.getByRole('button', { name: 'Menu' })
    const nav = document.getElementById(menu.getAttribute('aria-controls')!)!
    expect(nav).toHaveClass('hidden')
    await user.click(menu)
    expect(menu).toHaveAttribute('aria-expanded', 'true')
    expect(nav).not.toHaveClass('hidden')
    await user.tab()
    await user.keyboard('{Escape}')
    expect(menu).toHaveFocus()
    expect(menu).toHaveAttribute('aria-expanded', 'false')
    await user.click(menu)
    await user.click(screen.getByTestId('tab-plugins'))
    expect(menu).toHaveAttribute('aria-expanded', 'false')
  })

  it('persists only the two UI preference keys while switching locale and theme', async () => {
    const user = userEvent.setup()
    render(
      <LocaleProvider>
        <ThemeAndLocaleBar />
      </LocaleProvider>,
    )

    expect(screen.getByTestId('theme-system')).toHaveAttribute('aria-pressed', 'true')
    expect(document.documentElement).toHaveAttribute('data-theme', 'light')

    await user.click(screen.getByTestId('theme-dark'))
    expect(screen.getByTestId('theme-dark')).toHaveAttribute('aria-pressed', 'true')
    expect(document.documentElement).toHaveAttribute('data-theme', 'dark')
    expect(localStorage.getItem(THEME_STORAGE_KEY)).toBe('dark')

    await user.click(screen.getByTestId('theme-light'))
    expect(screen.getByTestId('theme-light')).toHaveAttribute('aria-pressed', 'true')
    expect(document.documentElement).toHaveAttribute('data-theme', 'light')
    expect(localStorage.getItem(THEME_STORAGE_KEY)).toBe('light')

    await user.click(screen.getByTestId('theme-system'))
    expect(screen.getByTestId('theme-system')).toHaveAttribute('aria-pressed', 'true')
    expect(document.documentElement).toHaveAttribute('data-theme', 'light')
    expect(localStorage.getItem(THEME_STORAGE_KEY)).toBe('system')

    await user.click(screen.getByTestId('locale-zh-CN'))
    expect(screen.getByTestId('locale-zh-CN')).toHaveAttribute('aria-pressed', 'true')
    expect(localStorage.getItem(LOCALE_STORAGE_KEY)).toBe('zh-CN')

    expect(localStorage.length).toBe(2)
    expect([localStorage.key(0), localStorage.key(1)].sort()).toEqual(
      [LOCALE_STORAGE_KEY, THEME_STORAGE_KEY].sort(),
    )
    expect(sessionStorage.length).toBe(0)
    expect(() => assertNoSecretPersistence(localStorage)).not.toThrow()

    localStorage.setItem('token', 'fake-token')
    expect(() => assertNoSecretPersistence(localStorage)).toThrow(/forbidden secret key/)
  })
})
