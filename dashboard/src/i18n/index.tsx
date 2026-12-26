import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from 'react'
import { en, type TranslationKey } from './en'
import { zhCN } from './zh-CN'

export type Locale = 'en' | 'zh-CN'
export type Theme = 'light' | 'dark' | 'system'

/** The only two browser storage keys this application is allowed to write. */
export const LOCALE_STORAGE_KEY = 'inferbraid.ui.locale'
export const THEME_STORAGE_KEY = 'inferbraid.ui.theme'

const dictionaries: Record<Locale, Record<TranslationKey, string>> = {
  en,
  'zh-CN': zhCN,
}

export interface I18nValue {
  locale: Locale
  theme: Theme
  /** Resolved light/dark value applied to data-theme and color-scheme. */
  resolvedTheme: 'light' | 'dark'
  setLocale: (locale: Locale) => void
  setTheme: (theme: Theme) => void
  t: (key: TranslationKey) => string
}

const defaultValue: I18nValue = {
  locale: 'en',
  theme: 'system',
  resolvedTheme: 'light',
  setLocale: () => {},
  setTheme: () => {},
  t: (key) => en[key],
}

const I18nContext = createContext<I18nValue>(defaultValue)

function readPreference(key: string): string | undefined {
  try {
    return typeof localStorage === 'undefined' ? undefined : (localStorage.getItem(key) ?? undefined)
  } catch {
    return undefined
  }
}

function writePreference(key: string, value: string): void {
  try {
    if (typeof localStorage !== 'undefined') localStorage.setItem(key, value)
  } catch {
    // Preferences are best-effort; secrets are never persisted.
  }
}

function initialLocale(): Locale {
  const saved = readPreference(LOCALE_STORAGE_KEY)
  if (saved === 'en' || saved === 'zh-CN') return saved
  const browser = typeof navigator === 'undefined'
    ? ''
    : (navigator.languages?.[0] ?? navigator.language ?? '')
  return (saved ?? browser).toLowerCase().startsWith('zh') ? 'zh-CN' : 'en'
}

function initialTheme(): Theme {
  const saved = readPreference(THEME_STORAGE_KEY)
  return saved === 'light' || saved === 'dark' || saved === 'system' ? saved : 'system'
}

function prefersDark(): boolean {
  try {
    return typeof window !== 'undefined' && typeof window.matchMedia === 'function'
      ? window.matchMedia('(prefers-color-scheme: dark)').matches
      : false
  } catch {
    return false
  }
}

/** Lightweight locale + theme provider; no external i18n dependency. */
export function LocaleProvider({ children }: { children: ReactNode }) {
  const [locale, setLocaleState] = useState<Locale>(initialLocale)
  const [theme, setThemeState] = useState<Theme>(initialTheme)
  const [systemDark, setSystemDark] = useState(prefersDark)

  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return
    const media = window.matchMedia('(prefers-color-scheme: dark)')
    const onChange = (event: MediaQueryListEvent) => setSystemDark(event.matches)
    media.addEventListener?.('change', onChange)
    return () => media.removeEventListener?.('change', onChange)
  }, [])

  const resolvedTheme: 'light' | 'dark' = theme === 'system' ? (systemDark ? 'dark' : 'light') : theme

  useEffect(() => {
    if (typeof document === 'undefined') return
    const root = document.documentElement
    root.setAttribute('data-theme', resolvedTheme)
    root.style.colorScheme = resolvedTheme
  }, [resolvedTheme])

  useEffect(() => {
    const root = document.documentElement
    const previous = root.lang
    root.lang = locale
    return () => { root.lang = previous }
  }, [locale])

  const setLocale = useCallback((next: Locale) => {
    setLocaleState(next)
    writePreference(LOCALE_STORAGE_KEY, next)
  }, [])

  const setTheme = useCallback((next: Theme) => {
    setThemeState(next)
    writePreference(THEME_STORAGE_KEY, next)
  }, [])

  const t = useCallback((key: TranslationKey) => dictionaries[locale][key] ?? en[key], [locale])
  const value = useMemo<I18nValue>(() => ({
    locale, theme, resolvedTheme, setLocale, setTheme, t,
  }), [locale, theme, resolvedTheme, setLocale, setTheme, t])

  return <I18nContext.Provider value={value}>{children}</I18nContext.Provider>
}

export function useI18n(): I18nValue {
  return useContext(I18nContext)
}

/** Translation function for the current locale; English is always the fallback. */
export function useT(): I18nValue['t'] {
  return useI18n().t
}

export type { TranslationKey } from './en'
