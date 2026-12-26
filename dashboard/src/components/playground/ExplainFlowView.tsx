import { useI18n } from '../../i18n'
import { playgroundCopy } from '../../i18n/playground'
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

type FlowCopy = typeof playgroundCopy.en

const lanesFor = (copy: FlowCopy): Array<Pick<FlowLane, 'id' | 'title' | 'subtitle'>> => [
  { id: 'entry-match', title: copy.entryMatch, subtitle: copy.entryOperationRouteKey },
  { id: 'l1', title: 'L1', subtitle: copy.matchFilterSelect },
  { id: 'l2', title: 'L2', subtitle: copy.filterScorePick },
  { id: 'execution', title: copy.executionPlan, subtitle: copy.selectedPool },
]

/** Horizontal stage cards derived from the redacted Explain trace. */
export function ExplainFlowView({ response, model, entryId }: {
  response: ExplainResponse | null
  model?: string
  entryId?: string
}) {
  const copy = playgroundCopy[useI18n().locale]
  const lanes = response ? buildFlowLanes(copy, response, { model, entryId }) : emptyLanes(copy)
  return (
    <div className="overflow-x-auto" data-testid="explain-flow">
      <div className="flex min-w-0 flex-col gap-3 xl:min-w-[880px] xl:flex-row" role="list" aria-label={copy.routingStages}>
        {lanes.map((lane) => (
          <section
            key={lane.id}
            role="listitem"
            className="min-w-[210px] flex-1 rounded-lg border border-slate-200 bg-white p-3 [[data-theme=dark]_&]:bg-slate-900"
            data-testid={`explain-stage-${lane.id}`}
          >
            <h3 className="text-sm font-semibold text-slate-900 [[data-theme=dark]_&]:text-slate-100">{lane.title}</h3>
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
              )) : <p className="muted text-xs">{copy.noEventsReported}</p>}
            </div>
          </section>
        ))}
      </div>
    </div>
  )
}

function emptyLanes(copy: FlowCopy): FlowLane[] {
  return lanesFor(copy).map((lane) => ({ ...lane, steps: [] }))
}

function buildFlowLanes(
  copy: FlowCopy,
  response: ExplainResponse,
  context: { model?: string; entryId?: string },
): FlowLane[] {
  const lanes = emptyLanes(copy)
  const byId = new Map(lanes.map((lane) => [lane.id, lane]))
  const entry = byId.get('entry-match')!
  const l1 = byId.get('l1')!
  const l2 = byId.get('l2')!
  const execution = byId.get('execution')!

  entry.steps.push({
    key: 'entry-0',
    label: `${copy.entry} ${context.entryId || copy.any} · ${copy.model.toLowerCase()} ${context.model || copy.any}`,
    status: copy.simulation,
    changed: false,
    details: [],
  })

  const trace = (response.trace ?? {}) as Record<string, unknown>
  const rawEvents = Array.isArray(trace.events) ? trace.events as TraceEvent[] : []
  let phase: 'l1' | 'l2' = 'l1'
  let sawL1Select = false
  let skippedL2 = false

  rawEvents.forEach((event, index) => {
    const stage = event.stage ?? 'stage'
    const status = event.status ?? 'unknown'
    if (stage === 'Score' && status === 'unsupported') {
      l2.steps.push({ key: 'skip-' + index, label: 'Score', status: copy.skippedExternalScoringIsNotSimulated, changed: false, details: [] })
      return
    }
    if (!['Match', 'Filter', 'Select', 'Score', 'Pick'].includes(stage)) return
    const detail = event.detail ?? {}
    if (status === 'skipped_l2') skippedL2 = true
    if (phase === 'l1' && stage === 'Select' && detail.selectedId) sawL1Select = true
    if (phase === 'l1' && sawL1Select && stage !== 'Select' && stage !== 'Failover') phase = 'l2'
    const target = stage === 'RequestAdmit' ? entry : phase === 'l2' ? l2 : l1
    const { changed, details } = describeChange(copy, detail)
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
    label: selected.poolId ? `${copy.pool} ${String(selected.poolId)}` : copy.noPoolSelected,
    status: skippedL2 ? 'external_pool_skips_l2' : 'plan',
    changed: Boolean(selected.poolId),
    details: [
      `${copy.revision}: ${response.revision}`,
    ],
  })
  return lanes
}

function describeChange(copy: FlowCopy, detail: Record<string, unknown>): { changed: boolean; details: string[] } {
  const details: string[] = []
  const before = stringList(detail.before)
  const after = stringList(detail.after)
  if (before && after) {
    const removed = before.filter((id) => !after.includes(id))
    const added = after.filter((id) => !before.includes(id))
    details.push(`${copy.candidates} ${before.length} → ${after.length}`)
    if (removed.length) details.push(`${copy.removed}: ${removed.join(', ')}`)
    if (added.length) details.push(`${copy.added}: ${added.join(', ')}`)
    return { changed: removed.length > 0 || added.length > 0, details }
  }
  if (Array.isArray(detail.scores)) {
    const scores = detail.scores
      .filter((item): item is Record<string, unknown> => Boolean(item) && typeof item === 'object')
      .map((item) => `${String(item.candidateId ?? '?')}=${String(item.score ?? '?')}`)
    details.push(`${copy.scores}: ${scores.slice(0, 6).join(', ') || copy.none}`)
    return { changed: scores.length > 0, details }
  }
  if (detail.selectedId) {
    details.push(`${copy.selected}: ${String(detail.selectedId)}`)
    return { changed: true, details }
  }
  if (detail.candidateId) details.push(`${copy.candidate}: ${String(detail.candidateId)}`)
  return { changed: false, details }
}

function stringList(value: unknown): string[] | null {
  if (!Array.isArray(value)) return null
  return value.filter((item): item is string => typeof item === 'string')
}
