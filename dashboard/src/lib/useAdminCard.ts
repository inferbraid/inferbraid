import { useCallback, useEffect, useRef, useState } from 'react'
import { queryFailure } from './availability'
import { denied } from './capabilities'

/** Each card owns its refresh generation. A failed read never becomes an empty success. */
export function useAdminCard<T>(load: () => Promise<T>, blocked?: string) {
  const seq = useRef(0)
  const [state, setState] = useState<{ value?: T; issue?: string; loading: boolean }>({ loading: true })
  const refresh = useCallback(async () => {
    if (blocked) return false
    const id = ++seq.current
    setState((previous) => ({ value: previous.value, loading: true }))
    try {
      const value = await load()
      if (id !== seq.current) return false
      setState({ value, loading: false })
      return true
    } catch (error) {
      if (id === seq.current) setState({ issue: queryFailure(error), loading: false })
      return false
    }
  }, [blocked, load])

  useEffect(() => {
    const generation = seq
    void refresh()
    return () => { generation.current++ }
  }, [refresh])
  return { ...state, ...(blocked ? { value: undefined, issue: blocked, loading: false } : {}),
    refresh, retry: blocked || state.issue === denied ? undefined : refresh }
}
