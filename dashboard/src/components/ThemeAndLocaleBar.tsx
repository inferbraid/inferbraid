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
    <div className="stack gap-2" data-testid="theme-locale-bar">
      <div className="flex items-center gap-2 text-xs text-slate-400">
        <Languages size={14} aria-hidden="true" /> {t('locale.label')}
      </div>
      <div className="flex gap-1" role="group" aria-label={t('locale.label')}>
        <button
          type="button"
          className={`btn py-1 text-xs ${locale === 'en' ? 'btn-primary' : ''}`}
          data-testid="locale-en"
          aria-pressed={locale === 'en'}
          onClick={() => setLocale('en')}
        >
          {t('locale.en')}
        </button>
        <button
          type="button"
          className={`btn py-1 text-xs ${locale === 'zh-CN' ? 'btn-primary' : ''}`}
          data-testid="locale-zh-CN"
          aria-pressed={locale === 'zh-CN'}
          onClick={() => setLocale('zh-CN')}
        >
          {t('locale.zhCN')}
        </button>
      </div>
      <div className="flex items-center gap-2 text-xs text-slate-400">{t('theme.label')}</div>
      <div className="flex flex-wrap gap-1" role="group" aria-label={t('theme.label')}>
        {themes.map(({ id, icon: Icon, labelKey }) => (
          <button
            key={id}
            type="button"
            className={`btn py-1 text-xs ${theme === id ? 'btn-primary' : ''}`}
            data-testid={`theme-${id}`}
            aria-pressed={theme === id}
            onClick={() => setTheme(id)}
          >
            <Icon size={13} aria-hidden="true" /> {t(labelKey)}
          </button>
        ))}
      </div>
    </div>
  )
}
