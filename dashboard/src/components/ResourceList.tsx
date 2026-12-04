import { ChevronRight, Trash2 } from 'lucide-react'
import type { ListedResource } from '../api/types'
import { resourceKey, resourceKindLabels } from '../lib/resourceKey'
import { SourceBadge } from './SourceBadge'

export interface ResourceListProps {
  resources: ListedResource[]
  selectedKey?: string
  onSelect: (resource: ListedResource) => void
  onDeleteRequest: (resource: ListedResource) => void
}

export function ResourceList({ resources, selectedKey, onSelect, onDeleteRequest }: ResourceListProps) {
  return (
    <table className="data-table table-fixed" data-testid="resource-table" aria-label="Configuration inventory">
      <thead>
        <tr>
          <th scope="col">Resource</th>
          <th scope="col" className="w-[36%] sm:w-37">Type / source</th>
          <th scope="col" className="w-12 sm:w-15"><span className="sr-only">Actions</span></th>
        </tr>
      </thead>
      <tbody>
        {resources.map((r) => {
          const key = resourceKey(r)
          const inspectable = r.kind !== 'route' && r.kind !== 'plugin'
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
                    aria-label={`Inspect ${path}`}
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
                <p className="mb-1.5 text-xs font-medium text-slate-700">{resourceKindLabels[r.kind]}</p>
                <SourceBadge source={r.meta.source} />
              </td>
              <td className="text-right">
                {inspectable ? (
                  <button
                    type="button"
                    className="icon-btn"
                    aria-label={`Delete ${path}`}
                    title={`Delete ${path}`}
                    onClick={(ev) => {
                      ev.stopPropagation()
                      onDeleteRequest(r)
                    }}
                    data-testid={`delete-${r.kind}-${r.meta.name}`}
                  >
                    <Trash2 size={16} aria-hidden="true" />
                  </button>
                ) : null}
              </td>
            </tr>
          )
        })}
      </tbody>
    </table>
  )
}
