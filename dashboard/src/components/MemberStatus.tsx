import type { Release } from '../api/types'
import { memberApplySummary } from '../lib/release'
import { FailureReasons } from './FailureReasons'

export function MemberStatus({ release }: { release?: Release | null }) {
  if (!release) {
    return <p className="muted">Select a release to view member apply status.</p>
  }
  return (
    <section className="stack" aria-label="Member apply status">
      <div>
        <h3>Member apply status</h3>
        <p className="muted mt-1 text-xs">Release <code>{release.id}</code> · {release.state}</p>
        <p className="mt-1 text-sm" data-testid="member-summary">{memberApplySummary(release.members)}</p>
      </div>
      {release.members?.length ? (
        <div className="overflow-auto rounded-lg border border-slate-200" tabIndex={0} role="region" aria-label="Release members">
          <table className="data-table">
            <thead>
              <tr>
                <th scope="col">Instance</th>
                <th scope="col">Session</th>
                <th scope="col">Prepared</th>
                <th scope="col">Applied revision</th>
              </tr>
            </thead>
            <tbody>
              {release.members.map((m) => (
                <tr key={m.instanceId}>
                  <td className="wrap-anywhere">{m.instanceId}</td>
                  <td className="wrap-anywhere">{m.sessionGeneration}</td>
                  <td>{m.prepared ? 'Yes' : 'No'}</td>
                  <td><code>{m.appliedRevision ?? '—'}</code></td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : null}
      <FailureReasons issues={release.issues} title="Readable failure reasons" />
    </section>
  )
}
