import { useEffect, useRef } from 'react'
import { TriangleAlert } from 'lucide-react'
import type { Source } from '../api/types'
import { CRD_DELETE_WARNING, deleteConfirmationMessage, isCrdSource } from '../lib/sources'

export interface DeleteConfirmProps {
  open: boolean
  resourceName: string
  source?: Source
  busy?: boolean
  error?: string | null
  onCancel: () => void
  onConfirm: () => void
}

export function DeleteConfirm({ open, resourceName, source, busy, error, onCancel, onConfirm }: DeleteConfirmProps) {
  const ref = useRef<HTMLDialogElement>(null)
  useEffect(() => {
    const dialog = ref.current
    if (!open || !dialog) return
    const trigger = document.activeElement
    dialog.showModal()
    return () => {
      dialog.close()
      if (trigger instanceof HTMLElement && trigger.isConnected) trigger.focus()
    }
  }, [open])
  if (!open) return null
  const crd = isCrdSource(source)
  return (
    <dialog
      ref={ref}
      className="modal"
      aria-labelledby="delete-title"
      aria-describedby="delete-description"
      onCancel={(event) => { event.preventDefault(); if (!busy) onCancel() }}
    >
      <div className="stack">
        <span className="icon-tile bg-rose-50 text-rose-700"><TriangleAlert size={20} aria-hidden="true" /></span>
        <h2 id="delete-title">Delete resource?</h2>
        <p id="delete-description" className="muted whitespace-pre-wrap wrap-anywhere">{deleteConfirmationMessage(source, resourceName)}</p>
        {crd ? (
          <p className="warn" data-testid="crd-reconcile-warning">
            {CRD_DELETE_WARNING}
          </p>
        ) : null}
        {error ? <p className="error" role="alert">{error}</p> : null}
        <div className="mt-2 flex flex-wrap justify-end gap-2">
          <button type="button" className="btn" onClick={onCancel} disabled={busy}>
            Cancel
          </button>
          <button type="button" className="btn btn-danger" onClick={onConfirm} disabled={busy} data-testid="confirm-delete">
            {busy ? 'Deleting…' : crd ? 'Delete mirror' : 'Delete resource'}
          </button>
        </div>
      </div>
    </dialog>
  )
}
