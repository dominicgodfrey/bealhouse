import { expect, test, type Browser, type Page, type Route } from '@playwright/test'
import { Client } from 'pg'

import { databaseURL, openConsole } from './support/owner'
import { stayFor } from './support/window'

/**
 * How screens behave while they wait, after a save, and when the session goes:
 * the things no single request shows, because they are about what is on the
 * screen between two of them.
 *
 * Each test slows one answer down with a route, so the moment in between is
 * long enough to look at.
 */

let owner: Awaited<ReturnType<typeof openConsole>>

test.beforeAll(async () => {
  owner = await openConsole()
})

test.afterAll(async () => {
  await owner?.close()
})

let visitor = 0

async function consolePage(browser: Browser, baseURL: string, width = 1280): Promise<Page> {
  visitor += 1
  const context = await browser.newContext({
    baseURL,
    viewport: { width, height: 800 },
    // Its own address to the rate limiter, as a11y.spec.ts does.
    extraHTTPHeaders: { 'X-Forwarded-For': `10.92.0.${(visitor % 250) + 1}` },
    locale: 'en-US',
    timezoneId: 'America/New_York',
  })
  await owner.signIn(context, baseURL)
  return context.newPage()
}

/** Holds every matching request after the first `pass` until `release` is called. */
function holdAfter(pass: number) {
  let seen = 0
  let release!: () => void
  const released = new Promise<void>((resolve) => (release = resolve))
  return {
    release,
    handler: async (route: Route) => {
      seen += 1
      if (seen > pass) await released
      await route.continue()
    },
  }
}

/**
 * A save asks the server for the screen again, and the screen stays where it
 * is while it does (P7-WEB-2). Every console screen used to put "Loading…"
 * above itself for the length of that request, pushing the page down and back
 * after every save.
 */
test('a console screen stays in place while it reloads after a save', async ({ browser, baseURL }) => {
  const page = await consolePage(browser, baseURL!)
  const hold = holdAfter(1)
  await page.route('**/api/admin/rates', hold.handler)

  await page.goto('/admin/rates')
  const seasons = page.getByRole('heading', { name: 'Seasons' })
  await expect(seasons).toBeVisible()
  const before = await seasons.boundingBox()

  await page.getByRole('button', { name: 'Rebuild the calendar' }).click()
  await expect(page.getByText(/nights priced\./)).toBeVisible()

  // The reload is being held: the grid must still be there, unmoved, with no
  // loading line pushed in above it.
  await expect(page.getByRole('status').filter({ hasText: /^Loading\b/ })).toHaveCount(0)
  await expect(seasons).toBeVisible()
  expect((await seasons.boundingBox())?.y).toBe(before?.y)

  hold.release()
  await page.context().close()
})

/**
 * Another day is another question, so the day just left goes at once rather
 * than staying on screen under the new day's heading until the answer comes.
 */
test('the Today board does not show one day under another day’s heading', async ({ browser, baseURL }) => {
  const page = await consolePage(browser, baseURL!)
  const hold = holdAfter(1)
  await page.route('**/api/admin/today*', hold.handler)

  await page.goto('/admin/today')
  await expect(page.getByRole('heading', { name: 'Arriving' })).toBeVisible()

  await page.getByRole('button', { name: 'The day after' }).click()
  await expect(page.getByRole('heading', { level: 1 })).not.toHaveText('Today')
  await expect(page.getByRole('heading', { name: 'Arriving' })).toHaveCount(0)
  await expect(page.getByRole('status').filter({ hasText: 'Loading today…' })).toBeVisible()

  hold.release()
  await expect(page.getByRole('heading', { name: 'Arriving' })).toBeVisible()
  await page.context().close()
})

/**
 * A session that has gone while the console is open is asked for again, on
 * whichever screen next loads, rather than reported (P7-WEB-1). Opening a tab
 * after the session lapsed, or after "Sign out everywhere" on another phone,
 * put "Not signed in." in a red box.
 */
test('a screen that loads after the session has gone asks for the passkey', async ({ browser, baseURL }) => {
  const page = await consolePage(browser, baseURL!)
  await page.goto('/admin/today')
  await expect(page.getByRole('heading', { name: 'Arriving' })).toBeVisible()

  // The session ends on the server, as it does when it lapses or is revoked.
  await page.context().clearCookies()

  await page.getByRole('link', { name: 'Bookings' }).click()
  await expect(page.getByRole('heading', { name: 'The Beal House console' })).toBeVisible()
  await expect(page.getByRole('alert')).toHaveCount(0)
  // Still the address the owner was heading for, so signing in lands there.
  await expect(page).toHaveURL(/\/admin\/bookings$/)
  await page.context().close()
})

/**
 * The console's card form when Stripe.js cannot be fetched: offline, or a
 * content blocker. `<Elements>` was handed the rejected promise and nothing
 * handled it (P7-WEB-3), as the pay page's had been before SWEEPWEB-2.
 *
 * The payment is answered here rather than opened, so nothing is charged and
 * no booking is needed: the test is of what the screen does with the answer.
 */
test('the console’s card form survives Stripe.js failing to load', async ({ browser, baseURL }) => {
  const page = await consolePage(browser, baseURL!)
  const errors: string[] = []
  page.on('pageerror', (err) => errors.push(err.message))

  await page.route('**/api/admin/bookings/*/collect', (route) =>
    route.fulfill({
      json: {
        code: 'BH-E2EXXX',
        clientSecret: 'pi_e2e_secret_e2e',
        publishableKey: 'pk_test_e2e',
        amountCents: 1000,
        devPayment: false,
      },
    }),
  )
  await page.route('https://js.stripe.com/**', (route) => route.abort())

  await page.goto('/admin/bookings/BH-E2EXXX/collect')
  await expect(page.getByRole('button', { name: 'Charge this card' })).toBeVisible()
  await page.waitForTimeout(1000)
  expect(errors).toEqual([])
  await page.context().close()
})

/**
 * A paid stay of this file's own, at offset 9 in the window, made fresh.
 */
async function paidStay(
  playwright: import('@playwright/test').PlaywrightWorkerArgs['playwright'],
  baseURL: string,
): Promise<string> {
  const stay = stayFor(9, 2)
  const db = new Client({ connectionString: databaseURL() })
  await db.connect()
  await db.query('DELETE FROM bookings WHERE checkin = $1', [stay.checkin])
  await db.end()

  const api = await playwright.request.newContext({
    baseURL,
    extraHTTPHeaders: { 'X-Forwarded-For': '10.92.1.1' },
  })
  try {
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
    return code
  } finally {
    await api.dispose()
  }
}

/**
 * A cancel the server refuses because the refund on screen has gone out of
 * date says to reload; the screen now does that itself, so the figure beside
 * the button is the current one (P7-WEB-4), as the guest's page has done
 * since SWEEPWEB-4. The refusal is answered here, so nothing is cancelled.
 */
test('a refused cancel in the console brings the figures up to date', async ({ browser, baseURL, playwright }) => {
  const code = await paidStay(playwright, baseURL!)
  const page = await consolePage(browser, baseURL!)

  let reads = 0
  await page.route(`**/api/admin/bookings/${code}`, async (route) => {
    reads += 1
    await route.continue()
  })
  await page.route(`**/api/admin/bookings/${code}/cancel`, (route) =>
    route.fulfill({
      status: 400,
      json: { error: 'what cancelling refunds has changed since this screen was opened' },
    }),
  )

  await page.goto(`/admin/bookings/${code}`)
  await page.getByRole('button', { name: 'Cancel this stay' }).click()
  await page.getByRole('button', { name: 'Yes, cancel this stay' }).click()

  await expect(page.getByRole('alert')).toBeVisible()
  await expect.poll(() => reads).toBe(2)
  // The note stays beside the button the owner pressed.
  await expect(page.getByRole('alert')).toBeVisible()
  await expect(page.getByRole('button', { name: 'Cancel this stay' })).toBeFocused()
  await page.context().close()
})
