import { useFormCopy } from './formCopy'
import type { Issue } from '../api/types'
import { formatIssues } from '../lib/validation'

export function FailureReasons({ issues, title: providedTitle }: { issues?: Issue[]; title?: string }) {
  const { copy } = useFormCopy()
  const title = providedTitle ?? copy('Failure reasons')
  const lines = formatIssues(issues)
  if (!lines.length) {
    return <p className="muted">{copy('No failure reasons.')}</p>
  }
  return (
    <section className="warn space-y-2" aria-label={title}>
      <h3>{title}</h3>
      <ul className="list-disc space-y-1 pl-5">
        {lines.map((line) => (
          <li key={line}>{line}</li>
        ))}
      </ul>
    </section>
  )
}
