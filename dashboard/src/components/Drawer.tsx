import { useFormCopy } from './formCopy'
import { useEffect, type ReactNode } from 'react'
import { X } from 'lucide-react'

export function Drawer({
  open,
  title,
  subtitle,
  onClose,
  children,
  testId,
}: {
  open: boolean
  title: string
  subtitle?: string
  onClose: () => void
  children: ReactNode
  testId?: string
}) {
  const { copy } = useFormCopy()
  useEffect(() => {
    if (!open) return
    function onKey(event: KeyboardEvent) {
      if (event.key === 'Escape') onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [open, onClose])

  if (!open) return null

  return (
    <div className="drawer-root" data-testid={testId} role="presentation">
      <button type="button" className="drawer-backdrop" aria-label={copy('Close panel')} onClick={onClose} />
      <aside className="drawer-panel" aria-labelledby="drawer-title">
        <header className="drawer-header">
          <div className="min-w-0 flex-1">
            <h2 id="drawer-title" className="text-lg font-semibold wrap-anywhere">{title}</h2>
            {subtitle ? <p className="muted mt-0.5 text-sm">{subtitle}</p> : null}
          </div>
          <button type="button" className="btn btn-ghost btn-icon" aria-label={copy('Close')} onClick={onClose}>
            <X size={18} aria-hidden="true" />
          </button>
        </header>
        <div className="drawer-body">{children}</div>
      </aside>
    </div>
  )
}