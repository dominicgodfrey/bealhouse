import { expect, test, type Browser, type Page } from '@playwright/test'

import { Client } from 'pg'

import { databaseURL } from './support/owner'
import { stayFor } from './support/window'

/**
 * What a guest is told about their money when things do not arrive in order: an
 * answer lost on the way, a payment that landed before the page asked, a tab
 * opened again days later.
 *
 * Mostly on answers given by a route rather than by the server, because the
 * moments these are about last a second and cannot be waited for.
 */

let visitor = 0

/** A guest of their own to the rate limiter, as a11y.spec.ts does it. */
async function guest(browser: Browser, baseURL: string): Promise<Page> {
  visitor += 1
  const context = await browser.newContext({
    baseURL,
    extraHTTPHeaders: { 'X-Forwarded-For': `10.94.0.${(visitor % 250) + 1}` },
    locale: 'en-US',
    timezoneId: 'America/New_York',
  })
  return context.newPage()
}

/**
 * Once a guest has opened the payment, their booking outlives its hold by half
 * an hour, so that a slow bank check can still land. The room does not: it is
 * back on sale within a minute, and somebody else may have it. Reloaded in that
 * half hour, the page said "Your room is held" over a Pay button.
 */
test('a hold that has gone is not shown as holding the room', async ({ browser, baseURL }) => {
  const stay = stayFor(4, 2)
  const page = await guest(browser, baseURL!)
  const db = new Client({ connectionString: databaseURL() })
  await db.connect()
  try {
    await db.query('DELETE FROM bookings WHERE checkin = $1', [stay.checkin])
    const api = page.context().request
    const rooms = (await (await api.get('/api/rooms')).json()) as { slug: string }[]
    const made = await api.post('/api/bookings', {
      data: {
        roomSlug: rooms[0].slug,
        checkin: stay.checkin,
        checkout: stay.checkout,
        guests: 2,
        guest: { name: 'E2E Slow', email: 'slow@example.test', phone: '603 555 0106' },
        acceptedPolicies: true,
      },
    })
    expect(made.ok(), await made.text()).toBeTruthy()
    const { code, payToken } = (await made.json()) as { code: string; payToken: string }
    const opened = await api.post(
      `/api/bookings/${code}/payment-intent?t=${encodeURIComponent(payToken)}`,
      { data: {} },
    )
    expect(opened.ok(), await opened.text()).toBeTruthy()

    // What the sweeper does when the hold runs out. The booking stays pending,
    // because a payment has been opened on it.
    await db.query(
      `DELETE FROM room_occupancy
        WHERE kind = 'hold' AND booking_id = (SELECT id FROM bookings WHERE code = $1)`,
      [code],
    )

    await page.goto(`/bookings/${code}`)
    await expect(page.getByText(code)).toBeVisible()
    await expect(page.getByRole('heading', { level: 1 })).toHaveText('Your hold has run out')
    await expect(page.getByRole('link', { name: /^Pay / })).toHaveCount(0)
    await expect(page.getByRole('link', { name: 'See what is free for these dates' })).toBeVisible()
  } finally {
    await db.query('DELETE FROM bookings WHERE checkin = $1', [stay.checkin])
    await db.end()
    await page.context().close()
  }
})
