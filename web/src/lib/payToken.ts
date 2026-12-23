/**
 * The payment token for a booking, kept between the pages of checkout (SEC-3).
 *
 * Opening a payment hands this browser Stripe's client secret, which reads the
 * payment back, the guest's email address with it. So the server opens one only
 * for a token it signed: handed to the browser that made the hold, in the answer
 * to that request, or carried on the payment link the inn emails. The booking
 * code alone is printed on paperwork and read out over the phone, and is not
 * enough.
 *
 * Local storage rather than this tab's session, because the guest goes to their
 * bank and back, may open the pay page in a new tab, and may close the tab and
 * come back to the hold from their history. The token pays for one booking and
 * does nothing else, it stops working a day after the hold, and entries past
 * their expiry are cleared whenever one is written.
 *
 * A copy is kept in memory beside it. Going from the hold to paying for it
 * loads no new page, so in a browser that refuses storage (cookies blocked, some
 * private modes) an ordinary booking still works. Without the copy such a guest
 * could hold a room and never pay for it: the pay page told them their link was
 * not valid, and they had followed none.
 *
 * Whether a token still works is the server's to say. Read here against a device
 * whose date is a day out, one a second old had already expired.
 */

import { serverNow } from './api'
import { local } from './storage'

const prefix = 'bh-pay:'

const memory = new Map<string, string>()

function key(code: string): string {
  return prefix + code.trim().toUpperCase()
}

/** When a token stops working, read from the expiry it carries. */
function expiresAt(token: string): number {
  const seconds = parseInt(token.split('.')[0] ?? '', 36)
  return Number.isFinite(seconds) ? seconds * 1000 : 0
}

/** Drops every stored token whose expiry has passed. */
function prune() {
  const now = serverNow()
  for (const k of local.keys()) {
    if (!k.startsWith(prefix)) continue
    if (expiresAt(local.get(k) ?? '') <= now) local.remove(k)
  }
}

export function rememberPayToken(code: string, token: string | undefined) {
  if (!token) return
  prune()
  memory.set(key(code), token)
  local.set(key(code), token)
}

export function recallPayToken(code: string): string | null {
  return local.get(key(code)) ?? memory.get(key(code)) ?? null
}
