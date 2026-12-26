import { useFormCopy } from './formCopy'
import { useEffect, useRef, type FormEventHandler, type ReactNode } from 'react'
import { ArrowLeft, X } from 'lucide-react'

export interface EditorDialogProps {
  open: boolean
  title: string
  subtitle?: string
  eyebrow?: string
  wide?: boolean
  busy?: boolean
  onClose: () => void
  onSubmit?: FormEventHandler<HTMLFormElement>
  primaryLabel?: string
  primaryDisabled?: boolean
  secondaryLabel?: string
  onSecondary?: () => void
  danger?: boolean
  testId?: string
  closeTestId?: string
  titleId?: string
  /** Current sub-step label shown in the fixed header. */
  step?: string
  /** When set, the header offers a back action to the previous sub-step (same dialog, no stacking). */
  onBack?: () => void
  backLabel?: string
  /** Extra content in the fixed footer (hints, secondary actions). */
  footerNote?: ReactNode
  footerExtra?: ReactNode
  children: ReactNode
}

/**
 * Centered write dialog: fixed header, scrollable body, optional fixed footer actions.
 * Matches the dashboard shell convention for create/edit flows.
 * Sub-step flows use `step` + `onBack` instead of opening a second dialog.
 */
export function EditorDialog({
  open,
  title,
  subtitle,
  eyebrow,
  wide,
  busy,
  onClose,
  onSubmit,
  primaryLabel,
  primaryDisabled,
  secondaryLabel: secondary,
  onSecondary,
  danger,
  testId,
  closeTestId = 'close-editor',
  titleId = 'editor-dialog-title',
  step,
  onBack,
  backLabel: back,
  footerNote,
  footerExtra,
  children,
}: EditorDialogProps) {
  const { copy } = useFormCopy()
  const secondaryLabel = secondary ?? copy("Cancel")
  const backLabel = back ?? copy("Back")
  const dialog = useRef<HTMLDialogElement>(null)

  useEffect(() => {
    const element = dialog.current
    if (!element) return
    if (open) {
      const trigger = document.activeElement
      element.showModal()
      return () => {
        element.close()
        if (trigger instanceof HTMLElement && trigger.isConnected) trigger.focus()
      }
    }
    element.close()
    return undefined
  }, [open])

  if (!open) return null

  const body = (
    <>
      <header className="editor-dialog-header">
        <div className="min-w-0 flex-1">
          {step ? <p className="eyebrow text-accent" data-testid="editor-dialog-step">{step}</p> : null}
          {eyebrow ? <p className="eyebrow text-accent">{eyebrow}</p> : null}
          <h2 id={titleId} className={eyebrow || step ? 'mt-1' : undefined}>{title}</h2>
          {subtitle ? <p className="muted mt-1 text-sm">{subtitle}</p> : null}
          {onBack ? (
            <button
              type="button"
              className="btn btn-ghost mt-2"
              disabled={busy}
              aria-label={backLabel}
              data-testid="editor-dialog-back"
              onClick={onBack}
            >
              <ArrowLeft size={15} aria-hidden="true" /> {backLabel}
            </button>
          ) : null}
        </div>
        <button
          type="button"
          className="icon-btn shrink-0 hover:bg-slate-100 hover:text-slate-900"
          aria-label={copy("Close")}
          data-testid={closeTestId}
          onClick={onClose}
          disabled={busy}
        >
          <X size={18} aria-hidden="true" />
        </button>
      </header>
      <div className="editor-dialog-body">{children}</div>
      {(onSubmit && primaryLabel) || footerNote || footerExtra ? (
        <footer className="editor-dialog-footer flex-wrap items-center">
          {footerNote ? <div className="mr-auto min-w-0 max-w-md text-left text-xs muted" data-testid="editor-dialog-footer-note">{footerNote}</div> : null}
          {footerExtra}
          <button
            type="button"
            className="btn"
            disabled={busy}
            onClick={() => { (onSecondary ?? onClose)() }}
          >
            {secondaryLabel}
          </button>
          {onSubmit && primaryLabel ? (
            <button
              type="submit"
              className={danger ? 'btn btn-danger' : 'btn btn-primary'}
              disabled={busy || primaryDisabled}
            >
              {busy ? copy("Working…") : primaryLabel}
            </button>
          ) : null}
        </footer>
      ) : null}
    </>
  )

  return (
    <dialog
      ref={dialog}
      className={wide ? 'modal modal-wide editor-dialog' : 'modal editor-dialog'}
      aria-labelledby={titleId}
      aria-busy={busy}
      data-testid={testId}
      onCancel={(event) => { event.preventDefault(); if (!busy) onClose() }}
      onClick={(event) => { if (event.target === event.currentTarget && !busy) onClose() }}
    >
      {onSubmit ? (
        <form className="editor-dialog-shell" onSubmit={onSubmit}>
          {body}
        </form>
      ) : (
        <div className="editor-dialog-shell">{body}</div>
      )}
    </dialog>
  )
}