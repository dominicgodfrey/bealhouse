// The payment token between making a hold and paying for it (lib/payToken.ts),
// in the browsers and on the devices where keeping it is not straightforward.
import './resolve.mjs'

import { test } from 'node:test'
import assert from 'node:assert/strict'

const HOUR = 3_600_000

/** A token as booking.Links signs it: its expiry in base 36, a dot, a signature. */
function tokenFor(ms: number): string {
  return `${Math.floor((Date.now() + ms) / 1000).toString(36)}.c2lnbmF0dXJl`
}

function shelf(): Storage {
  const kept = new Map<string, string>()
  return {
    get length() {
      return kept.size
    },
    key: (i) => [...kept.keys()][i] ?? null,
    getItem: (k) => kept.get(k) ?? null,
    setItem: (k, v) => void kept.set(k, v),
    removeItem: (k) => void kept.delete(k),
    clear: () => kept.clear(),
  }
}

/** The `window` lib/storage.ts reads, with each store open or refused. */
function browser(refused: boolean) {
  const stores = { localStorage: shelf(), sessionStorage: shelf() }
  Object.defineProperty(globalThis, 'window', {
    configurable: true,
    value: Object.defineProperties(
      {},
      Object.fromEntries(
        (['localStorage', 'sessionStorage'] as const).map((name) => [
          name,
          {
            get() {
              if (refused) throw new DOMException('The site may not store data here.', 'SecurityError')
              return stores[name]
            },
          },
        ]),
      ),
    ),
  })
}

const { recallPayToken, rememberPayToken } = await import('../src/lib/payToken.ts')
const { request } = await import('../src/lib/api.ts')

test('a token kept with the hold is there for the pay page', () => {
  browser(false)
  const token = tokenFor(24 * HOUR)
  rememberPayToken('BH-KEPT22', token)
  assert.equal(recallPayToken('bh-kept22'), token)
  assert.equal(recallPayToken('BH-ELSE22'), null)
})

// Safari with "Block All Cookies", Chrome told to block site data. The guest
// made the hold and pressed Pay in one tab, with nothing closed or reloaded,
// and was told "this link is not valid, or has expired". The room was held for
// them and there was no way to pay for it.
test('a browser that refuses storage can still pay for the hold it has just made', () => {
  browser(true)
  const token = tokenFor(24 * HOUR)
  rememberPayToken('BH-SHUT22', token)
  assert.equal(recallPayToken('BH-SHUT22'), token)
})

// The token's expiry is an instant on the server's clock. Read against a device
// whose date is a day or more ahead, a token a second old has already expired.
// Everything else that counts to a server instant uses serverNow() (P3-DATES-2).
test('a device whose date is wrong does not throw the token away', async (t) => {
  browser(false)
  const token = tokenFor(24 * HOUR)
  const right = Date.now
  const answered = new Date(right()).toUTCString()

  t.mock.method(Date, 'now', () => right() + 25 * HOUR)
  t.mock.method(globalThis, 'fetch', async () => new Response('{}', { headers: { Date: answered } }))
  // Any answer from the inn is what tells the page how wrong the device is;
  // the one to making the hold always comes first.
  await request('/api/bookings')

  rememberPayToken('BH-FAST22', token)
  assert.equal(recallPayToken('BH-FAST22'), token)
})
