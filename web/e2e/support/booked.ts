import { createHmac } from 'node:crypto'

import { expect, type PlaywrightWorkerArgs } from '@playwright/test'
import { Client } from 'pg'

import { databaseURL } from './owner'
import { stayFor } from './window'

/** A booking that has been held and paid for, and the things that reach it. */
export type Paid = { code: string; token: string; slug: string; guestId: string }

/**
 * A stay that is booked and paid, at `offset` in the window (window.ts), made
 * fresh: anything already on those nights is deleted first, since a retry
 * would otherwise find the first attempt's booking in its way.
 */
export async function paidStay(
  playwright: PlaywrightWorkerArgs['playwright'],
  baseURL: string,
  offset: number,
  visitor: string,
): Promise<Paid> {
  const stay = stayFor(offset, 2)
  const db = new Client({ connectionString: databaseURL() })
  await db.connect()
  const api = await playwright.request.newContext({
    baseURL,
    extraHTTPHeaders: { 'X-Forwarded-For': visitor },
  })
  try {
    await db.query('DELETE FROM bookings WHERE checkin = $1', [stay.checkin])

    const rooms = (await (await api.get('/api/rooms')).json()) as { slug: string }[]
    const made = await api.post('/api/bookings', {
      data: {
        roomSlug: rooms[0].slug,
        checkin: stay.checkin,
        checkout: stay.checkout,
        guests: 2,
        guest: { name: 'E2E Behaviour', email: 'behaviour@example.test', phone: '603 555 0104' },
        acceptedPolicies: true,
      },
    })
    expect(made.ok(), await made.text()).toBeTruthy()
    const { code, payToken } = (await made.json()) as { code: string; payToken: string }
    const intent = `/api/bookings/${code}/payment-intent?t=${encodeURIComponent(payToken)}`
    expect((await api.post(intent, { data: {} })).ok()).toBeTruthy()
    expect((await api.post(`/api/dev/pay/${code}`, { data: {} })).ok()).toBeTruthy()
    await expect
      .poll(async () => ((await (await api.get(`/api/bookings/${code}`)).json()) as { status: string }).status)
      .toBe('confirmed')

    const { rows } = await db.query<{ guest_id: string }>(
      'SELECT guest_id FROM bookings WHERE code = $1',
      [code],
    )
    return { code, token: manageToken(code), slug: rooms[0].slug, guestId: rows[0].guest_id }
  } finally {
    await api.dispose()
    await db.end()
  }
}

/** The manage link a confirmation email carries, signed the way the server signs it. */
export function manageToken(code: string): string {
  const exp = Math.floor(Date.now() / 1000 + 3600).toString(36)
  const mac = createHmac('sha256', 'e2e-not-a-secret')
    .update(code.toUpperCase())
    .update(Buffer.from([0]))
    .update(exp)
    .digest('base64url')
  return `${exp}.${mac}`
}
