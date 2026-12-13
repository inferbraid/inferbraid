import type { AdminClient } from '../api/client'
import type { Status } from '../api/types'
import { RevocationsPanel } from '../components/revocations/RevocationsPanel'

export interface RevocationsPageProps {
  client: AdminClient
  status: Status
  /** Credential / plugin version IDs from the snapshot for the create dialog dropdown. */
  versionOptions?: string[]
  /** Prefill and open the create dialog from a credential row inline action. */
  initialVersionId?: string
  /** Hook for the credential-list inline entry. */
  onCreateFromCredential?: (versionId: string) => void
}

export function RevocationsPage({ client, status, versionOptions, initialVersionId, onCreateFromCredential }: RevocationsPageProps) {
  return (
    <RevocationsPanel
      client={client}
      status={status}
      versionOptions={versionOptions}
      initialVersionId={initialVersionId}
      onCreateFromCredential={onCreateFromCredential}
    />
  )
}

export type { RevocationsPanelProps } from '../components/revocations/RevocationsPanel'
