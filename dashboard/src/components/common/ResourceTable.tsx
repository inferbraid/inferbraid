import { useFormCopy } from '../formCopy'
import type { ReactNode } from 'react'
import { ChevronRight, Pencil, Trash2 } from 'lucide-react'
import type { ListedResource } from '../../api/types'
import { resourceKey, resourceKindLabels } from '../../lib/resourceKey'
import { SourceBadge } from '../SourceBadge'

export interface ResourceTableProps {
  resources: ListedResource[]
  selectedKey?: string
  /** When true, hide the type column (already filtered by a type tab). */
  hideKind?: boolean
  onSelect: (resource: ListedResource) => void
  onDeleteRequest?: (resource: ListedResource) => void
  /** Inline per-row actions (probe, sync, add route, badges…). */
  rowExtras?: (resource: ListedResource) => ReactNode
  extraColumnLabel?: string
}

/**
 * Same row identity and testids as the original inventory table, with an
 * optional inline actions column for the declarative editing workflows.
 */
export function ResourceTable({
  resources, selectedKey, hideKind, onSelect, onDeleteRequest, rowExtras, extraColumnLabel,
}: ResourceTableProps) {
  const { copy, known } = useFormCopy()
  return (
    <table className="data-table table-fixed" data-testid="resource-table" aria-label={copy('Configuration inventory')}>
      <thead>
        <tr>
          <th scope="col">{copy('Resource')}</th>
          {!hideKind ? <th scope="col" className="w-[28%] sm:w-36">{copy('Type / source')}</th> : <th scope="col" className="w-[22%] sm:w-28">{copy('Source')}</th>}
          {rowExtras ? <th scope="col" className="w-[26%] sm:w-52">{extraColumnLabel ?? copy('Related')}</th> : null}
          <th scope="col" className="w-20 sm:w-24"><span className="sr-only">{copy('Actions')}</span></th>
        </tr>
      </thead>
      <tbody>
        {resources.map((r) => {
          const key = resourceKey(r)
          const inspectable = r.kind !== 'plugin'
          const deletable = r.kind === 'entry' || r.kind === 'pool' || r.kind === 'credential' || r.kind === 'route'
          const selected = selectedKey === key
          const name = r.displayName ?? r.meta.name
          const path = `${r.meta.namespace}/${name}`
          return (
            <tr
              key={key}
              className={selected ? 'bg-indigo-50/80' : inspectable ? 'cursor-pointer hover:bg-slate-50' : undefined}
              onClick={inspectable ? () => onSelect(r) : undefined}
              data-testid={`resource-row-${r.kind}-${name}`}
            >
              <td>
                {inspectable ? (
                  <button
                    type="button"
                    className="resource-link"
                    aria-label={copy('Edit {0}', path)}
                    aria-controls="resource-inspector"
                    aria-pressed={selected}
                    onClick={(event) => { event.stopPropagation(); onSelect(r) }}
                  >
                    {name} <ChevronRight className="shrink-0" size={14} aria-hidden="true" />
                  </button>
                ) : <p className="font-semibold wrap-anywhere">{name}</p>}
                <p className="muted mt-1 text-xs wrap-anywhere">
                  <span>{r.meta.namespace}</span>{r.summary ? ` · ${r.summary}` : ''}
                </p>
                <p className="mt-1 truncate font-mono text-xs text-slate-500" title={r.meta.revision}>{r.meta.revision}</p>
              </td>
              <td>
                {!hideKind ? <p className="mb-1.5 text-xs font-medium text-inherit">{known(resourceKindLabels[r.kind])}</p> : null}
                <SourceBadge source={r.meta.source} />
              </td>
              {rowExtras ? (
                <td onClick={(event) => event.stopPropagation()} data-testid={`resource-row-extras-${r.kind}-${name}`}>
                  {rowExtras(r)}
                </td>
              ) : null}
              <td className="text-right">
                <div className="inline-flex items-center justify-end gap-0.5">
                  {inspectable ? (
                    <button
                      type="button"
                      className="icon-btn hover:bg-indigo-50 hover:text-accent"
                      aria-label={copy('Open editor for {0}', path)}
                      title={copy('Edit {0}', path)}
                      onClick={(ev) => {
                        ev.stopPropagation()
                        onSelect(r)
                      }}
                      data-testid={`edit-${r.kind}-${r.meta.name}`}
                    >
                      <Pencil size={15} aria-hidden="true" />
                    </button>
                  ) : null}
                  {deletable && onDeleteRequest ? (
                    <button
                      type="button"
                      className="icon-btn"
                      aria-label={copy('Delete {0}', path)}
                      title={copy('Delete {0}', path)}
                      onClick={(ev) => {
                        ev.stopPropagation()
                        onDeleteRequest(r)
                      }}
                      data-testid={`delete-${r.kind}-${r.meta.name}`}
                    >
                      <Trash2 size={16} aria-hidden="true" />
                    </button>
                  ) : null}
                </div>
              </td>
            </tr>
          )
        })}
      </tbody>
    </table>
  )
}
