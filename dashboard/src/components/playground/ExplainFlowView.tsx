import type { ExplainResponse } from '../../api/types'

interface TraceEvent {
  stage?: string
  mountId?: string
  status?: string
  detail?: Record<string, unknown>
}

interface FlowLane {
  id: 'entry-match' | 'l1' | 'l2' | 'execution'
  title: string
  subtitle: string
  steps: FlowStep[]
}

interface FlowStep {
  key: string
  label: string
  status: string
  changed: boolean
  details: string[]
}

const LANES: Array<Pick<FlowLane, 'id' | 'title' | 'subtitle'>> = [
  { id: 'entry-match', title: 'Entry Match', subtitle: 'Entry, operation, route key' },
  { id: 'l1', title: 'L1', subtitle: 'Match / Filter / Select' },
  { id: 'l2', title: 'L2', subtitle: 'Filter / Score / Pick' },
  { id: 'execution', title: 'Execution Plan', subtitle: 'Selected pool and endpoint' },
]

/** Horizontal stage cards derived from the redacted Explain trace. */
export function ExplainFlowView({ response, model, entryId, customHeaders, sessionKey }: {
  response: ExplainResponse | null
  model?: string
  entryId?: string
  customHeaders?: Record<string, string>
  sessionKey?: string
}) {
  const lanes = response ? buildFlowLanes(response, { model, entryId, customHeaders, sessionKey }) : emptyLanes()
  return (
    <div className="overflow-x-auto" data-testid="explain-flow">
      <div className="flex min-w-[880px] gap-3" role="list" aria-label="Routing stages">
        {lanes.map((lane) => (
          <section
            key={lane.id}
            role="listitem"
            className="min-w-[210px] flex-1 rounded-lg border border-slate-200 bg-white p-3"
            data-testid={`explain-stage-${lane.id}`}
          >
            <h3 className="text-sm font-semibold text-slate-900">{lane.title}</h3>
            <p className="muted mt-0.5 text-xs">{lane.subtitle}</p>
            <div className="mt-3 stack gap-2">
              {lane.steps.length ? lane.steps.map((step) => (
                <div
                  key={step.key}
                  className={`rounded-md border px-2 py-1.5 text-xs ${
                    step.changed ? 'border-indigo-300 bg-indigo-50 text-indigo-900' : 'border-slate-200 bg-slate-50 text-slate-700'
                  }`}
                  data-testid={step.changed ? `explain-change-${lane.id}` : undefined}
                >
                  <p className="font-medium wrap-anywhere">{step.label}</p>
                  <p className="font-mono text-[11px] opacity-80">{step.status}</p>
                  {step.details.map((detail) => (
                    <p key={detail} className="mt-1 wrap-anywhere font-mono text-[11px]">{detail}</p>
                  ))}
                </div>
              )) : <p className="muted text-xs">No events reported.</p>}
            </div>
          </section>
        ))}
      </div>
    </div>
  )
}

function emptyLanes(): FlowLane[] {
  return LANES.map((lane) => ({ ...lane, steps: [] }))
}

function buildFlowLanes(
  response: ExplainResponse,
  context: { model?: string; entryId?: string; customHeaders?: Record<string, string>; sessionKey?: string },
): FlowLane[] {
  const lanes = emptyLanes()
  const byId = new Map(lanes.map((lane) => [lane.id, lane]))
  const entry = byId.get('entry-match')!
  const l1 = byId.get('l1')!
  const l2 = byId.get('l2')!
  const execution = byId.get('execution')!

  entry.steps.push({
    key: 'entry-0',
    label: `Entry ${context.entryId || '(entry)'} · model ${context.model || '(any)'}`,
    status: 'matched',
    changed: false,
    details: [
      ...(context.sessionKey ? [`session: ${context.sessionKey}`] : []),
      ...Object.entries(context.customHeaders ?? {}).map(([name, value]) => `${name}: ${value}`),
    ],
  })

  const trace = (response.trace ?? {}) as Record<string, unknown>
  const rawEvents = Array.isArray(trace.events) ? trace.events as TraceEvent[] : []
  let phase: 'l1' | 'l2' = 'l1'
  let sawL1Select = false
  let skippedL2 = false

  rawEvents.forEach((event, index) => {
    const stage = event.stage ?? 'stage'
    const status = event.status ?? 'unknown'
    const detail = event.detail ?? {}
    if (status === 'skipped_l2') skippedL2 = true
    if (phase === 'l1' && stage === 'Select' && detail.selectedId) sawL1Select = true
    if (phase === 'l1' && sawL1Select && stage !== 'Select' && stage !== 'Failover') phase = 'l2'
    const target = stage === 'RequestAdmit' ? entry : phase === 'l2' ? l2 : l1
    const { changed, details } = describeChange(detail)
    target.steps.push({
      key: `${stage}-${index}`,
      label: `${stage}${event.mountId ? ` · ${event.mountId}` : ''}`,
      status,
      changed,
      details,
    })
  })

  const selected = trace.selected && typeof trace.selected === 'object'
    ? trace.selected as Record<string, unknown>
    : {}
  execution.steps.push({
    key: 'execution-selected',
    label: selected.poolId ? `Pool ${String(selected.poolId)}` : 'No pool selected',
    status: skippedL2 ? 'external_pool_skips_l2' : 'plan',
    changed: Boolean(selected.poolId || selected.endpointId),
    details: [
      ...(selected.endpointId ? [`endpoint: ${String(selected.endpointId)}`] : []),
      ...(selected.endpointGeneration ? [`generation: ${String(selected.endpointGeneration)}`] : []),
      `revision: ${response.revision}`,
    ],
  })
  return lanes
}

function describeChange(detail: Record<string, unknown>): { changed: boolean; details: string[] } {
  const details: string[] = []
  const before = stringList(detail.before)
  const after = stringList(detail.after)
  if (before && after) {
    const removed = before.filter((id) => !after.includes(id))
    const added = after.filter((id) => !before.includes(id))
    details.push(`candidates ${before.length} → ${after.length}`)
    if (removed.length) details.push(`removed: ${removed.join(', ')}`)
    if (added.length) details.push(`added: ${added.join(', ')}`)
    return { changed: removed.length > 0 || added.length > 0, details }
  }
  if (Array.isArray(detail.scores)) {
    const scores = detail.scores
      .filter((item): item is Record<string, unknown> => Boolean(item) && typeof item === 'object')
      .map((item) => `${String(item.candidateId ?? '?')}=${String(item.score ?? '?')}`)
    details.push(`scores: ${scores.slice(0, 6).join(', ') || 'none'}`)
    return { changed: scores.length > 0, details }
  }
  if (detail.selectedId) {
    details.push(`selected: ${String(detail.selectedId)}`)
    return { changed: true, details }
  }
  if (detail.reason) details.push(String(detail.reason))
  if (detail.candidateId) details.push(`candidate: ${String(detail.candidateId)}`)
  if (detail.endpointId) details.push(`endpoint: ${String(detail.endpointId)}`)
  return { changed: false, details }
}

function stringList(value: unknown): string[] | null {
  if (!Array.isArray(value)) return null
  return value.filter((item): item is string => typeof item === 'string')
}
