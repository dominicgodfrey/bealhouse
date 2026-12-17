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
 * their expiry are cleared whenever one is written. Storage that refuses (some
 * private modes) costs only the convenience: the pay page then says to get in
 * touch with the inn.
 */

import { local } from './storage'

const prefix = 'bh-pay:'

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
  const now = Date.now()
  for (const k of local.keys()) {
    if (!k.startsWith(prefix)) continue
    if (expiresAt(local.get(k) ?? '') <= now) local.remove(k)
  }
}

export function rememberPayToken(code: string, token: string | undefined) {
  if (!token) return
  prune()
  local.set(key(code), token)
}

export function recallPayToken(code: string): string | null {
  const token = local.get(key(code))
  return token && expiresAt(token) > Date.now() ? token : null
}
