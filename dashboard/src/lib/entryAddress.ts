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
