import { ClipboardCheck } from 'lucide-react'
import type { PreviewResponse } from '../api/types'
import { FailureReasons } from './FailureReasons'

export function DiffView({ preview }: { preview?: PreviewResponse | null }) {
  if (!preview) {
    return (
      <div className="empty-state">
        <span className="icon-tile"><ClipboardCheck size={18} aria-hidden="true" /></span>
        <p className="font-semibold">No preview yet</p>
        <p className="muted text-sm">Run Preview to review the candidate revision and selected declarations.</p>
      </div>
    )
  }
  const diff = preview.diff
  return (
    <section className="stack" aria-label="Release diff">
      <h2>Preview diff</h2>
      {diff?.summary ? <p>{diff.summary}</p> : null}
      {diff?.candidateRevision ? <p>Candidate revision: <code>{diff.candidateRevision}</code></p> : null}
      {diff?.selected?.length ? (
        <div className="rounded-lg border border-slate-200 bg-slate-50 p-3">
          <strong>Selected declarations</strong>
          <ul className="mt-1 space-y-1">
            {diff.selected.map(({ namespace, kind, name, revision }) => (
              <li className="wrap-anywhere" key={JSON.stringify([kind, namespace, name, revision])}>
                <span className="badge badge-neutral">{kind}</span>{' '}<code>{namespace}/{name}</code>{' '}
                <code className="muted">{revision}</code>
              </li>
            ))}
          </ul>
        </div>
      ) : null}
      <DiffList label="Added" items={diff?.added} />
      <DiffList label="Changed" items={diff?.changed} />
      <DiffList label="Removed" items={diff?.removed} />
      {preview.issues?.length ? (
        <FailureReasons issues={preview.issues} title="Preview issues" />
      ) : (
        <p className="ok">No preview issues</p>
      )}
    </section>
  )
}

function DiffList({ label, items }: { label: string; items?: string[] }) {
  if (!items?.length) return null
  return (
    <div>
      <strong>{label}</strong>
      <ul className="mt-1 list-disc space-y-1 pl-5">
        {items.map((item) => (
          <li key={item}>
            <code>{item}</code>
          </li>
        ))}
      </ul>
    </div>
  )
}
