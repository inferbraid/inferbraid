import { useState, type FormEvent } from 'react'
import { Play, Waypoints } from 'lucide-react'
import type { ExplainResponse } from '../api/types'

export interface ExplainPanelProps {
  onExplain: (input: {
    namespace: string
    entryId: string
    path: string
    model?: string
  }) => Promise<ExplainResponse>
}

export function ExplainPanel({ onExplain }: ExplainPanelProps) {
  const [namespace, setNamespace] = useState('default')
  const [entryId, setEntryId] = useState('chat')
  const [path, setPath] = useState('/v1/chat/completions')
  const [model, setModel] = useState('')
  const [result, setResult] = useState<ExplainResponse | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  async function handleSubmit(e: FormEvent) {
    e.preventDefault()
    if (busy) return
    setBusy(true)
    setError(null)
    setResult(null)
    try {
      const res = await onExplain({
        namespace,
        entryId,
        path,
        model: model || undefined,
      })
      setResult(res)
    } catch (err) {
      setError(err instanceof Error ? err.message : 'explain failed')
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="grid min-w-0 items-start gap-5 lg:grid-cols-[minmax(0,1fr)_minmax(0,1.3fr)]" data-testid="explain-panel">
      <form className="panel panel-body" onSubmit={handleSubmit} aria-labelledby="explain-input-title" aria-busy={busy}>
        <div>
          <h2 id="explain-input-title">Request inputs</h2>
          <p className="muted mt-1">Use the same entry, path, and model as your inference request.</p>
        </div>
        <fieldset className="grid-2" disabled={busy}>
          <label>
            Namespace
            <input value={namespace} onChange={(e) => setNamespace(e.target.value)} required />
          </label>
          <label>
            Entry ID
            <input value={entryId} onChange={(e) => setEntryId(e.target.value)} required />
          </label>
          <label className="sm:col-span-2">
            Path
            <input value={path} onChange={(e) => setPath(e.target.value)} required />
          </label>
          <label className="sm:col-span-2">
            Model (optional)
            <input value={model} onChange={(e) => setModel(e.target.value)} placeholder="Public model name" />
          </label>
        </fieldset>
        <div className="border-t border-slate-200 pt-4">
          <button type="submit" className="btn btn-primary" disabled={busy}>
            <Play size={16} aria-hidden="true" /> {busy ? 'Running…' : 'Run explain'}
          </button>
        </div>
      </form>
      <section className="panel panel-body" aria-labelledby="explain-result-title" aria-busy={busy}>
        <h2 id="explain-result-title">Routing trace</h2>
        {error ? <p className="error" role="alert">{error}</p> : result ? (
          <div className="stack" data-testid="explain-result">
            <div className="flex flex-wrap items-center gap-2">
              <p className="muted">Revision <code>{result.revision}</code></p>
              {result.stub ? <span className="badge badge-pending">Stub response</span> : null}
            </div>
            {result.message ? <p>{result.message}</p> : null}
            <pre tabIndex={0} aria-label="Routing trace JSON">{JSON.stringify(result.trace, null, 2)}</pre>
          </div>
        ) : (
          <div className="empty-state rounded-lg border border-dashed border-slate-200 bg-slate-50">
            <span className="icon-tile"><Waypoints size={20} aria-hidden="true" /></span>
            <p className="muted" role="status">{busy ? 'Running diagnostics…' : 'Run Explain to see the routing trace.'}</p>
          </div>
        )}
      </section>
    </div>
  )
}
