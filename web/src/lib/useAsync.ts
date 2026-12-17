import { useEffect, useRef, useState } from 'react'

// A minimal replacement for a data-fetching library. Every screen, the
// console's included, loads what it shows through this and reloads after a
// save; ARCHITECTURE.md's Stack section records that TanStack Query was
// planned and not needed. Reaching for it would be a dependency carrying a
// hook, until caching, retries or background refresh start paying for
// themselves.

export type Async<T> = {
  /**
   * What the last request for these `deps` answered, or null while there is
   * none yet. Never what another set of deps answered, unless `keep` asked
   * for that.
   */
  data: T | null
  error: Error | null
  /** A request is in flight: the first one, or a reload with `data` still shown. */
  loading: boolean
  /**
   * Asks again for the same thing, after a save changed it. What is on screen
   * stays there until the answer replaces it, and stays if the answer is a
   * failure, which then shows beside it.
   */
  reload: () => void
}

type Answer<T> = {
  data: T | null
  error: Error | null
  loading: boolean
  /** The deps the request in flight, or the one that answered, was for. */
  deps: unknown[] | null
}

/**
 * Runs `load` whenever `deps` change, discarding the result of a request that
 * has been superseded — a guest editing dates fires several of these, and the
 * slowest must not be the one that wins.
 *
 * Two different kinds of asking again, and they look different on purpose
 * (P7-WEB-2):
 *
 * - **New `deps` are a different question**, so the old answer goes at once,
 *   in the same render: the console's Today board moved to tomorrow, or the
 *   calendar to next month, used to draw the day or month just left under the
 *   new one's heading until the new answer arrived. `keep` is for a list that
 *   narrows as somebody types, where the previous results under the box are
 *   the right thing to look at until the next ones come.
 * - **`reload()` is the same question again**, after a save. The answer stays
 *   on screen meanwhile. Every console screen used to put "Loading…" above it
 *   for the length of the request, which pushed the whole screen down and back
 *   after every save, and a failed reload took the screen away entirely.
 *
 * A screen therefore shows its `<Loading>` only while it has nothing else to
 * show: `loading && !data`.
 */
export function useAsync<T>(
  load: () => Promise<T>,
  deps: unknown[],
  { keep = false }: { keep?: boolean } = {},
): Async<T> {
  const [answer, setAnswer] = useState<Answer<T>>({
    data: null,
    error: null,
    loading: true,
    deps: null,
  })
  const [nonce, setNonce] = useState(0)

  // The deps the effect last ran for, to tell a reload from a new question.
  const ran = useRef<unknown[] | null>(null)

  useEffect(() => {
    let current = true
    const fresh = ran.current === null || !sameDeps(ran.current, deps)
    ran.current = deps
    setAnswer((prev) => ({ data: fresh && !keep ? null : prev.data, error: null, loading: true, deps }))

    load().then(
      (data) => current && setAnswer({ data, error: null, loading: false, deps }),
      (error: Error) =>
        // A failed reload leaves what was there; a failed new question has
        // nothing of its own to leave.
        current && setAnswer((prev) => ({ data: fresh ? null : prev.data, error, loading: false, deps })),
    )

    return () => {
      current = false
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [...deps, nonce])

  const reload = () => setNonce((n) => n + 1)

  // The render in which the deps change comes before the effect above has run,
  // and would otherwise draw the old answer under the new question once.
  if (answer.deps !== null && !keep && !sameDeps(answer.deps, deps)) {
    return { data: null, error: null, loading: true, reload }
  }
  return { data: answer.data, error: answer.error, loading: answer.loading, reload }
}

function sameDeps(a: unknown[], b: unknown[]): boolean {
  return a.length === b.length && a.every((value, i) => Object.is(value, b[i]))
}
