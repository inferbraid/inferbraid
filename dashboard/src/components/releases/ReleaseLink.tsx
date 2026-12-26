import { useFormCopy } from '../formCopy'
import { useLayoutEffect, useState } from 'react'
import type { AdminClient } from '../../api/client'
import type { Release } from '../../api/types'

export function ReleaseLink({ id, releaseGroup }: Pick<Release, 'id' | 'releaseGroup'>) {
  const { copy } = useFormCopy()
  return <a className="btn btn-secondary" href={`?${new URLSearchParams({ releaseId: id, releaseGroup })}`} target="_blank" rel="noreferrer">{copy("Release link")}</a>
}

type Evidence = { target: string; desired?: string; applied?: string }

export function ReleaseDetail({ client, id, group, onSignOut }: {
  client: AdminClient; id: string; group: string; onSignOut: () => void
}) {
  const { copy } = useFormCopy()
  const [view, setView] = useState<Evidence | null>()
  const [refresh, reload] = useState(0)
  useLayoutEffect(() => {
    let active = true
    setView(undefined)
    async function load() {
      if (!id || !group || !client.can('releases.read', undefined, group) || !client.can('status.read', undefined, group)) throw Error()
      const [release, status] = await Promise.all([client.getRelease(id), client.getStatus()])
      if (release.id !== id || release.releaseGroup !== group || !release.candidateRevision) throw Error()
      const groups = status.releaseGroups ?? []
      const matches = groups.filter(g => g.releaseGroup === group)
      const desired = matches.length === 1 ? matches[0].desiredRevision : undefined
      const local = desired && groups.length === 1 && status.committedRevision === desired &&
        (!status.releaseGroup || status.releaseGroup === group) && status.applied === true
      if (active) setView({ target: release.candidateRevision, desired, applied: local ? status.appliedRevision : undefined })
    }
    void load().catch(() => { if (active) setView(null) })
    return () => { active = false }
  }, [client, id, group, refresh])
  return <main className="panel panel-body mx-auto mt-16 max-w-lg stack gap-3">
    <h1>{copy("Release")} <code>{id}</code></h1>
    {view === undefined ? copy("Checking release…") : view === null ? <p role="alert">{copy("Release unavailable")}</p> :
      <dl><dt>{copy("Release group")}</dt><dd>{group}</dd>
        <dt>{copy("This release target")}</dt><dd>{view.target}</dd>
        <dt>{copy("Current desired revision")}</dt><dd>{view.desired || copy("Unknown")}</dd>
        <dt>{copy("Locally applied revision")}</dt><dd>{view.applied || copy("Unknown")}</dd>
      </dl>}
    <button className="btn" onClick={() => reload(n => n + 1)}>{copy("Refresh")}</button>
    <button onClick={onSignOut}>{copy("Sign out")}</button>
  </main>
}
