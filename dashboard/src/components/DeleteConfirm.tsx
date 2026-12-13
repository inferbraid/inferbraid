import { useEffect, useRef } from 'react'
import { TriangleAlert } from 'lucide-react'
import type { Source } from '../api/types'
import { CRD_DELETE_WARNING, deleteConfirmationMessage, isCrdSource } from '../lib/sources'
import type { ResourceReference } from './common/references'

export interface DeleteConfirmProps {
  open: boolean
  resourceName: string
  source?: Source
  busy?: boolean
  error?: string | null
  /** Local best-effort dependency list; Admin validation remains authoritative. */
  references?: ResourceReference[]
  onCancel: () => void
  onConfirm: () => void
}

export function DeleteConfirm({ open, resourceName, source, busy, error, references = [], onCancel, onConfirm }: DeleteConfirmProps) {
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
        {references.length ? (
          <div className="warn" data-testid="delete-references">
            <p className="font-medium">Still referenced by {references.length} declaration(s):</p>
            <ul className="mt-1 list-inside list-disc text-xs">
              {references.map((ref) => (
                <li key={`${ref.label}-${ref.field}`} className="wrap-anywhere">
                  <code>{ref.label}</code> · {ref.field}
                </li>
              ))}
            </ul>
            <p className="mt-1 text-xs">Remove or repoint these references first. Admin re-checks dependencies and may reject this delete.</p>
          </div>
        ) : null}
        {error ? (
          <p className="error" role="alert" data-testid="delete-backend-feedback">
            Admin rejected the delete: {error}
          </p>
        ) : null}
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
