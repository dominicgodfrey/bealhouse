/**
 * The browser's storage, for the few conveniences this site keeps in it: the
 * payment token (payToken.ts), the hold a tab just made (Confirm.tsx), and the
 * one reload after a deploy (main.tsx).
 *
 * What a booking cannot do without is also kept in memory by the file that keeps
 * it here; the rest is a convenience. So every call gives up quietly rather than
 * throw. A browser refusing the site storage — Chrome told to
 * block sites from saving data, a locked-down work machine, some private
 * modes — throws the moment a page so much as reads `localStorage`, not only
 * when it writes. The guards used to be written out at each place that used
 * it, and the one that was missed, in the loader for the payment page's code,
 * turned an emailed payment link into "This page did not load" for exactly
 * those guests. One copy here is the guard nobody has to remember.
 */

export type Stored = {
  get(key: string): string | null
  set(key: string, value: string): void
  remove(key: string): void
  /** Every key there now, for a sweep that removes some of them. */
  keys(): string[]
}

function guarded(open: () => Storage): Stored {
  function attempt<T>(use: (store: Storage) => T, otherwise: T): T {
    try {
      return use(open())
    } catch {
      return otherwise
    }
  }

  return {
    get: (key) => attempt((store) => store.getItem(key), null),
    set: (key, value) => attempt((store) => store.setItem(key, value), undefined),
    remove: (key) => attempt((store) => store.removeItem(key), undefined),
    keys: () =>
      attempt((store) => {
        const keys: string[] = []
        for (let i = 0; i < store.length; i++) {
          const key = store.key(i)
          if (key !== null) keys.push(key)
        }
        return keys
      }, []),
  }
}

/** Kept across tabs and visits. */
export const local = guarded(() => window.localStorage)

/** This tab's, gone with it. */
export const session = guarded(() => window.sessionStorage)
