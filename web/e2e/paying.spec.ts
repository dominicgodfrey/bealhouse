import { expect, test, type Browser, type Page } from '@playwright/test'

import { Client } from 'pg'

import { booking } from './support/answers'
import { databaseURL } from './support/owner'
import { fakeStripe } from './support/stripe'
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

/**
 * Stripe sends a guest back with "succeeded" in the address, and the address
 * stays in the tab and in the history. A week before the stay the card is
 * refused, the guest is emailed that the balance is still owed, and they go
 * back to that tab: the page took the old address for a payment just made, hid
 * what was owed and said "Nothing more is needed from you."
 */
test('a payment made weeks ago is not announced when the balance is refused', async ({ browser, baseURL }) => {
  const page = await guest(browser, baseURL!)
  let answer = booking()
  await page.route('**/api/bookings/BH-E2EAAA', (route) => route.fulfill({ json: answer }))

  await page.goto(
    '/bookings/BH-E2EAAA?payment_intent=pi_e2e&payment_intent_client_secret=pi_e2e_secret_e2e&redirect_status=succeeded',
  )
  await expect(page.getByText('Your stay is confirmed.')).toBeVisible()
  // The secret reads the payment back, the guest's email with it, and has no
  // business in the history once the payment has settled.
  await expect.soft(page).not.toHaveURL(/client_secret/)

  // Refused: still confirmed, still owing, and no date left to charge it on.
  answer = booking({ balanceChargeOn: undefined })
  await page.reload()

  await expect(page.getByText('BH-E2EAAA')).toBeVisible()
  await expect(page.getByRole('heading', { name: 'Your booking', level: 1 })).toBeVisible()
  await expect(page.getByText(/Payment received|Your payment went through/)).toHaveCount(0)
  await page.context().close()
})

/** The pay page for a held room, with Stripe's side of it given by fakeStripe. */
async function payPage(browser: Browser, baseURL: string): Promise<Page> {
  const page = await guest(browser, baseURL)
  await page.route('**/api/bookings/BH-E2EAAA', (route) =>
    route.fulfill({
      json: booking({
        status: 'pending',
        paidCents: 0,
        outstandingCents: 43400,
        holdExpiresAt: new Date(Date.now() + 10 * 60_000).toISOString(),
      }),
    }),
  )
  await page.route('**/api/bookings/BH-E2EAAA/payment-intent*', (route) =>
    route.fulfill({
      status: 201,
      json: {
        clientSecret: 'pi_e2e_secret_e2e',
        publishableKey: 'pk_test_e2e',
        amountCents: 21700,
        devPayment: false,
      },
    }),
  )
  return page
}

/**
 * A guest who has paid and goes back to the pay page before the inn has heard
 * is given the same payment, and Stripe's form refuses to start on one that has
 * already succeeded (docs.stripe.com/changelog/clover/2025-09-30/client-secret-reuse).
 * The page took that for a form that had not loaded, and told somebody whose
 * card had just been charged that "nothing has been charged".
 */
test('a payment already taken is not described as nothing charged', async ({ browser, baseURL }) => {
  const page = await payPage(browser, baseURL!)
  await fakeStripe(page, { form: 'loaderror', paymentStatus: 'succeeded' })

  await page.goto('/bookings/BH-E2EAAA/pay')
  await expect(page.getByText('Payment received. Confirming your booking…')).toBeVisible()
  await expect(page.getByText(/nothing has been charged/)).toHaveCount(0)
  await page.context().close()
})

/**
 * The same payment met from the other side: the phone lost Stripe's answer, the
 * guest pressed Pay again, and Stripe refused the second try because the first
 * had gone through. Its refusal was shown as the payment having failed.
 */
test('a second press on a payment that went through is not shown as a failure', async ({ browser, baseURL }) => {
  const page = await payPage(browser, baseURL!)
  await fakeStripe(page, {
    form: 'ready',
    paymentStatus: 'succeeded',
    confirm: {
      error: {
        type: 'invalid_request_error',
        code: 'payment_intent_unexpected_state',
        message: 'You cannot confirm this PaymentIntent because it has already succeeded.',
        payment_intent: { id: 'pi_e2e', status: 'succeeded' },
      },
    },
  })

  await page.goto('/bookings/BH-E2EAAA/pay')
  await page.getByRole('button', { name: 'Pay and confirm' }).click()
  await expect(page.getByText('Payment received. Confirming your booking…')).toBeVisible()
  await expect(page.getByRole('alert')).toHaveCount(0)
  await page.context().close()
})

/** And the ordinary failures go on being called failures. */
test('a card form that did not load, and a declined card, still say so', async ({ browser, baseURL }) => {
  const unloaded = await payPage(browser, baseURL!)
  await fakeStripe(unloaded, { form: 'loaderror', paymentStatus: 'requires_payment_method' })
  await unloaded.goto('/bookings/BH-E2EAAA/pay')
  await expect(unloaded.getByRole('alert')).toContainText('nothing has been charged')
  await unloaded.context().close()

  const declined = await payPage(browser, baseURL!)
  await fakeStripe(declined, {
    form: 'ready',
    paymentStatus: 'requires_payment_method',
    confirm: {
      error: {
        type: 'card_error',
        code: 'card_declined',
        message: 'Your card was declined.',
        payment_intent: { id: 'pi_e2e', status: 'requires_payment_method' },
      },
    },
  })
  await declined.goto('/bookings/BH-E2EAAA/pay')
  await declined.getByRole('button', { name: 'Pay and confirm' }).click()
  await expect(declined.getByRole('alert')).toContainText('Your card was declined.')
  await expect(declined).toHaveURL(/\/pay$/)
  await declined.context().close()
})

/**
 * Back from the bank, or from the booking after paying, a browser may bring the
 * pay page back as it was left instead of loading it: a button saying
 * "Processing payment…" that could never be pressed again. The browser's own
 * event is sent here, because the suite's browser keeps no pages.
 */
test('the pay page brought back by the Back button can be used again', async ({ browser, baseURL }) => {
  const page = await payPage(browser, baseURL!)
  await fakeStripe(page, { form: 'ready', paymentStatus: 'requires_action', leaves: true })

  await page.goto('/bookings/BH-E2EAAA/pay')
  await page.getByRole('button', { name: 'Pay and confirm' }).click()
  await expect(page.getByRole('button', { name: 'Processing payment…' })).toBeDisabled()

  const broughtBack = () =>
    page.evaluate(() => {
      window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true }))
    })
  await broughtBack()
  await expect(page.getByRole('button', { name: 'Pay and confirm' })).toBeEnabled()

  // And once it has been paid, the booking.
  await page.unrouteAll()
  await page.route('**/api/bookings/BH-E2EAAA', (route) => route.fulfill({ json: booking() }))
  await page.route('**/api/bookings/BH-E2EAAA/payment-intent*', (route) =>
    route.fulfill({ status: 409, json: { error: 'this booking has already been paid' } }),
  )
  await broughtBack()
  await expect(page.getByText('Your stay is confirmed.')).toBeVisible()
  await page.context().close()
})

/**
 * Somebody a long time over the card form pays after the booking has lapsed,
 * and comes back a moment before the inn has heard. They were told the hold had
 * run out and offered other rooms, and the page asked nothing more.
 */
test('a payment that lands after the hold lapsed is waited for', async ({ browser, baseURL }) => {
  const page = await guest(browser, baseURL!)
  let answer = booking({ status: 'expired', paidCents: 0, outstandingCents: 43400 })
  await page.route('**/api/bookings/BH-E2EAAA', (route) => route.fulfill({ json: answer }))

  await page.goto('/bookings/BH-E2EAAA?redirect_status=succeeded')
  await expect(page.getByText('Payment received. Updating your booking…')).toBeVisible()
  await expect(page.getByText(/This hold ran out/)).toHaveCount(0)
  await expect(page.getByRole('link', { name: 'See what is free for these dates' })).toHaveCount(0)

  answer = booking()
  await expect(page.getByText('Your stay is confirmed.')).toBeVisible()
  await expect(page).toHaveURL(/BH-E2EAAA$/)
  await page.context().close()
})

/**
 * A phone locked on "Payment received" stops asking while it sleeps. On waking,
 * more than the half minute the page waits had gone by, so it gave up without
 * asking again, though the inn had confirmed the stay minutes before.
 */
test('a phone that slept through the confirmation wakes to a confirmed stay', async ({ browser, baseURL }) => {
  const page = await guest(browser, baseURL!)
  let answer = booking({ status: 'pending', paidCents: 0, outstandingCents: 43400 })
  await page.route('**/api/bookings/BH-E2EAAA', (route) => route.fulfill({ json: answer }))

  await page.clock.install()
  await page.goto('/bookings/BH-E2EAAA?redirect_status=succeeded')
  await expect(page.getByText('Payment received. Confirming your booking…')).toBeVisible()

  // Asleep: the page's clock stops, and any question already asked is answered
  // before the stay is confirmed.
  await page.clock.pauseAt(Date.now() + 5_000)
  await page.waitForTimeout(500)
  answer = booking()

  // Awake five minutes later. Each timer due fires once, as it does on a phone.
  await page.clock.fastForward('05:00')
  await expect(page.getByText('Your stay is confirmed.')).toBeVisible()
  await expect(page.getByText(/still finishing your booking/)).toHaveCount(0)
  await page.context().close()
})

/**
 * With guests allowed to book twelve months ahead, which the settings screen
 * offers, the note under the calendar names the last day they can arrive and
 * the arrows stop at the month before it. The arrivals in between, and the
 * stays that end after it, could not be picked at all.
 */
test('the calendar reaches the last arrival it says can be booked', async ({ browser, baseURL }) => {
  const page = await guest(browser, baseURL!)
  await page.clock.setFixedTime(new Date('2026-12-22T17:00:00Z'))

  const day = 86_400_000
  await page.route('**/api/calendar?*', (route) => {
    // One room free every night, up to the end of the longest stay from the
    // last arrival, as the server answers a picker that names no end.
    const from = '2026-12-22'
    const to = '2028-01-22'
    return route.fulfill({
      json: {
        from,
        to,
        guests: 2,
        rooms: [
          {
            slug: 'blue-room',
            spans: [
              { start: from, minStays: Array((Date.parse(to) - Date.parse(from)) / day).fill(2) },
            ],
          },
        ],
        maxStayNights: 31,
        lastArrival: '2027-12-22',
      },
    })
  })

  await page.goto('/search')
  await page.getByRole('button', { name: /Add your dates/ }).click()
  await expect(page.getByText(/booked online up to Wed, Dec 22, 2027/)).toBeVisible()

  const arrive = page.locator('[data-date="2027-12-22"]')
  const next = page.getByRole('button', { name: 'Next month' })
  for (let i = 0; i < 24 && !(await arrive.isVisible()) && (await next.isEnabled()); i++) await next.click()

  await expect(arrive, 'the last arrival on sale is not on the calendar').toBeVisible()
  await expect(arrive).toHaveAttribute('aria-disabled', 'false')
  await arrive.click()

  // A week from then, in whichever month that falls.
  const leave = page.locator('[data-date="2027-12-29"]')
  await expect(leave).toHaveAttribute('aria-disabled', 'false')
  await leave.click()
  await expect(page.getByRole('button', { name: /Dec 22.*Dec 29/ })).toBeVisible()
  await page.context().close()
})

/**
 * A page's code that cannot be fetched is asked for again with one reload, and
 * a note in session storage is what makes it one. Where storage is refused the
 * note is never kept, so the page reloaded itself for as long as it was open
 * instead of saying that it had not loaded.
 */
test('a page whose code is missing says so in a browser that refuses storage', async ({ browser, baseURL }) => {
  const page = await guest(browser, baseURL!)
  await page.addInitScript(() => {
    for (const name of ['localStorage', 'sessionStorage']) {
      Object.defineProperty(window, name, {
        configurable: true,
        get() {
          throw new DOMException('The site may not store data here.', 'SecurityError')
        },
      })
    }
  })
  await page.route('**/assets/Pay-*.js', (route) => route.abort())
  let documents = 0
  page.on('request', (request) => {
    if (request.isNavigationRequest()) documents += 1
  })

  await page.goto('/bookings/BH-E2EAAA/pay')
  await expect(page.getByRole('heading', { name: 'This page did not load' })).toBeVisible()
  expect(documents).toBeLessThanOrEqual(2)
  await page.context().close()
})
