import type { AdminClient } from '../api/client'
import type { ResourceSelection, Status } from '../api/types'
import { ReleaseHistoryTab } from '../components/releases/ReleaseHistoryTab'

export interface ReleasesHistoryPageProps {
  client: AdminClient
  status: Status
  /** Current draft declarations, used to compare with a historical selection. */
  currentSelections?: ResourceSelection[] | ((releaseGroup: string) => ResourceSelection[])
}

export function ReleasesHistoryPage({ client, status, currentSelections }: ReleasesHistoryPageProps) {
  return <ReleaseHistoryTab client={client} status={status} currentSelections={currentSelections} />
}

export type { ReleaseHistoryTabProps } from '../components/releases/ReleaseHistoryTab'
