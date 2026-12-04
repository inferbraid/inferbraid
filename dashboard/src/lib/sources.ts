import type { Source } from '../api/types'

export function isCrdSource(source: Source | undefined): boolean {
  return (source?.kind ?? '').toLowerCase() === 'crd'
}

export function sourceLabel(source: Source | undefined): string {
  if (!source?.kind) return 'unknown'
  if (isCrdSource(source)) {
    const ext = source.externalId ? ` (${source.externalId})` : ''
    return `CRD${ext}`
  }
  return source.kind.toUpperCase()
}

/**
 * Deleting a CRD-sourced gateway mirror does not delete the Kubernetes CRD.
 * Operator will re-reconcile and may recreate the Admin record.
 */
export const CRD_DELETE_WARNING =
  'This Admin record was synced from a Kubernetes CRD. Deleting it removes only the gateway-side mirror; it does not delete the CRD. If the CRD still exists, the Operator will re-reconcile and may recreate this record on the next sync.'

export function deleteConfirmationMessage(source: Source | undefined, resourceName: string): string {
  const base = `Delete Admin resource "${resourceName}"?`
  if (isCrdSource(source)) {
    return `${base}\n\n${CRD_DELETE_WARNING}`
  }
  return `${base}\n\nThis removes the API-sourced declaration from the control plane.`
}
