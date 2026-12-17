import { useEffect, useState } from 'react'

// A minimal replacement for a data-fetching library. Every screen, the
// console's included, loads what it shows through this and reloads after a
// save; ARCHITECTURE.md's Stack section records that TanStack Query was
// planned and not needed. Reaching for it would be a dependency carrying a
// hook, until caching, retries or background refresh start paying for
// themselves.

export type Async<T> = {
  data: T | null
  error: Error | null
  loading: boolean
}

/**
 * Runs `load` whenever `deps` change, discarding the result of a request that
 * has been superseded — a guest editing dates fires several of these, and the
 * slowest must not be the one that wins.
 */
export function useAsync<T>(load: () => Promise<T>, deps: unknown[]): Async<T> {
  const [state, setState] = useState<Async<T>>({ data: null, error: null, loading: true })

  useEffect(() => {
    let current = true
    setState((prev) => ({ ...prev, loading: true, error: null }))

    load().then(
      (data) => current && setState({ data, error: null, loading: false }),
      (error: Error) => current && setState({ data: null, error, loading: false }),
    )

    return () => {
      current = false
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, deps)

  return state
}
