import type { ModelRow } from '../components/models/ModelsHubPanel'

// Listener names do not encode a scheme or port. Use the configured public origin.
export function entryAddress(origin: string, row: Pick<ModelRow, 'entryHost' | 'prefix' | 'listener'>) {
  try {
    const url = new URL(origin)
    const host = row.entryHost
    const prefix = row.prefix ?? '/'
    if (!row.listener || !host || !/^[a-z0-9.-]+$/i.test(host) || host.includes('..') ||
      !/^https?:$/.test(url.protocol) || url.username || url.password || url.search || url.hash ||
      !/^\/[a-zA-Z0-9_./-]*$/.test(prefix) || prefix.split('/').some(p => p === '..' || p === '.')) return
    url.hostname = host
    if (url.hostname !== host.toLowerCase()) return
    return url.origin + prefix.replace(/\/+$/, '')
  } catch { return }
}

/** Restore an explicit selection only while both of its declarations still match. */
export function selectedModelRow(rows: ModelRow[], selected: ModelRow) {
  const matches = rows.filter(row =>
    row.namespace === selected.namespace && row.releaseGroup === selected.releaseGroup &&
    row.entryId === selected.entryId && row.entryRevision === selected.entryRevision &&
    row.routeName === selected.routeName && row.revision === selected.revision &&
    row.model === selected.model && row.operationId === selected.operationId)
  return matches.length === 1 ? matches[0] : undefined
}
