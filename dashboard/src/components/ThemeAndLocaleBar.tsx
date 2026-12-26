import { Languages, Monitor, Moon, Sun } from 'lucide-react'
import { useI18n, type Theme } from '../i18n'

const themes: { id: Theme; icon: typeof Sun; labelKey: 'theme.light' | 'theme.dark' | 'theme.system' }[] = [
  { id: 'light', icon: Sun, labelKey: 'theme.light' },
  { id: 'dark', icon: Moon, labelKey: 'theme.dark' },
  { id: 'system', icon: Monitor, labelKey: 'theme.system' },
]

/** Sidebar footer: Chinese/English switch and Light/Dark/System theme switch. */
export function ThemeAndLocaleBar({ compact = false }: { compact?: boolean }) {
  const { locale, theme, setLocale, setTheme, t } = useI18n()
  const nextTheme = themes[(themes.findIndex((item) => item.id === theme) + 1) % themes.length]

  if (compact) {
    return (
      <div className="flex flex-wrap items-center gap-1" data-testid="theme-locale-bar">
        <button
          type="button"
          className="side-link lg:w-auto lg:justify-center"
          data-testid="locale-toggle"
          aria-label={`${t('locale.label')}: ${t(locale === 'en' ? 'locale.zhCN' : 'locale.en')}`}
          title={t('locale.label')}
          onClick={() => setLocale(locale === 'en' ? 'zh-CN' : 'en')}
        >
          <Languages size={16} aria-hidden="true" />
          <span className="text-xs">{locale === 'en' ? 'EN' : '中'}</span>
        </button>
        <button
          type="button"
          className="side-link lg:w-auto lg:justify-center"
          data-testid="theme-toggle"
          aria-label={`${t('theme.label')}: ${t(nextTheme.labelKey)}`}
          title={t('theme.label')}
          onClick={() => setTheme(nextTheme.id)}
        >
          <nextTheme.icon size={16} aria-hidden="true" />
        </button>
      </div>
    )
  }

  return (
    <div className="flex flex-wrap items-center justify-between gap-1 py-1" data-testid="theme-locale-bar">
      <div className="flex gap-0.5 rounded-lg bg-white/5 p-0.5" role="group" aria-label={t('locale.label')}>
        {(['en', 'zh-CN'] as const).map(language => (
          <button type="button" key={language} className="side-option px-2"
            data-testid={`locale-${language}`} aria-label={t(language === 'en' ? 'locale.en' : 'locale.zhCN')} lang={language}
            aria-pressed={locale === language} onClick={() => setLocale(language)}>
            {language === 'en' ? 'EN' : '中文'}
          </button>
        ))}
      </div>
      <div className="flex gap-0.5 rounded-lg bg-white/5 p-0.5" role="group" aria-label={t('theme.label')}>
        {themes.map(({ id, icon: Icon, labelKey }) => (
          <button type="button" key={id} className="side-option w-8" data-testid={`theme-${id}`}
            aria-label={t(labelKey)} title={t(labelKey)} aria-pressed={theme === id}
            onClick={() => setTheme(id)}>
            <Icon size={15} aria-hidden="true" />
          </button>
        ))}
      </div>
    </div>
  )
}
