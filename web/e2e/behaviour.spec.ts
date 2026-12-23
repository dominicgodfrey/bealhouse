import { expect, test, type Browser, type Page, type Route } from '@playwright/test'

import { Client } from 'pg'

import { paidStay } from './support/booked'
import { databaseURL, openConsole } from './support/owner'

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
 * handled it (P7-WEB-3), as the pay page's had been before SWEEPWEB-2. It says
 * what the pay page says, and offers to try again.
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
  await expect(page.getByRole('alert')).toContainText('The card form did not load, so nothing has been charged.')
  await expect(page.getByRole('button', { name: 'Try again' })).toBeVisible()
  expect(errors).toEqual([])
  await page.context().close()
})

/**
 * A cancel the server refuses because the refund on screen has gone out of
 * date says to reload; the screen now does that itself, so the figure beside
 * the button is the current one (P7-WEB-4), as the guest's page has done
 * since SWEEPWEB-4. The refusal is answered here, so nothing is cancelled.
 */
test('a refused cancel in the console brings the figures up to date', async ({ browser, baseURL, playwright }) => {
  const { code } = await paidStay(playwright, baseURL!, 9, '10.92.1.1')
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

/**
 * Both public forms that write to the inbox send once, however the second
 * press arrives, and end on the thank-you with the focus on it. They are one
 * piece of code now (P7-WEB-6); this holds both pages to it. The server's
 * answer is given here, so no message lands in the owner's inbox.
 */
test('the contact and events forms send once and say thank you', async ({ browser, baseURL }) => {
  for (const [path, message] of [
    ['/about', 'Your message'],
    ['/events', 'What are you thinking of?'],
  ] as const) {
    const context = await browser.newContext({ baseURL })
    const origin = new URL(baseURL!).origin
    await context.route(
      (url) => url.origin !== origin,
      (route) => route.abort(),
    )
    const page = await context.newPage()
    let posts = 0
    let release!: () => void
    const released = new Promise<void>((resolve) => (release = resolve))
    await page.route('**/api/inquiries', async (route) => {
      posts += 1
      await released
      await route.fulfill({ status: 201, body: '' })
    })

    await page.goto(path)
    await page.getByLabel('Your name').fill('E2E Writer')
    await page.getByLabel('Email').fill('writer@example.test')
    await page.getByLabel(message).fill('A question.')
    await page.getByRole('button', { name: 'Send it' }).click()
    await expect(page.getByRole('button', { name: 'Sending…' })).toBeDisabled()
    await page.getByLabel('Your name').press('Enter')

    release()
    await expect(page.getByRole('heading', { name: 'Thank you' })).toBeFocused()
    expect(posts, path).toBe(1)
    await page.context().close()
  }
})

/**
 * The three endpoints that answer success with an empty body that is not a
 * 204 — a refund and a payment link queued (202) and a message received (201)
 * — were each read as JSON, which threw, so every one that worked was shown as
 * a failure: "Failed to execute 'json' on 'Response'". An owner was told a
 * refund had not gone when it had, and a guest that their message had not
 * arrived when it had (P7-WEB-7).
 *
 * This one goes to the real server: the answer it sends is the thing under
 * test. The refund is against the development processor.
 */
test('a refund the server accepts is shown as accepted', async ({ browser, baseURL, playwright }) => {
  const { code } = await paidStay(playwright, baseURL!, 8, '10.92.1.2')
  const page = await consolePage(browser, baseURL!)

  await page.goto(`/admin/bookings/${code}`)
  await page.getByLabel('How much?').fill('10')
  await page.getByRole('button', { name: 'Send this back' }).click()
  await page.getByRole('button', { name: 'Yes, send it back' }).click()

  await expect(page.getByText(/queued to go back to the guest/)).toBeVisible()
  await expect(page.getByRole('alert')).toHaveCount(0)
  await page.context().close()
})

test('a message the server accepts is thanked for', async ({ browser, baseURL }) => {
  const context = await browser.newContext({
    baseURL,
    extraHTTPHeaders: { 'X-Forwarded-For': '10.92.2.1' },
  })
  const origin = new URL(baseURL!).origin
  await context.route(
    (url) => url.origin !== origin,
    (route) => route.abort(),
  )
  const page = await context.newPage()

  await page.goto('/about')
  await page.getByLabel('Your name').fill('E2E Writer')
  await page.getByLabel('Email').fill('writer@example.test')
  await page.getByLabel('Your message').fill('Testing the contact form from the e2e suite.')
  await page.getByRole('button', { name: 'Send it' }).click()

  await expect(page.getByRole('heading', { name: 'Thank you' })).toBeVisible()
  await context.close()

  // The row it wrote, which nothing else here clears.
  const db = new Client({ connectionString: databaseURL() })
  await db.connect()
  await db.query("DELETE FROM event_inquiries WHERE email = 'writer@example.test'")
  await db.end()
})

/**
 * The bookings list is long after a year or two, and it is never cut off with
 * nothing said: coming to the bottom of it asks for more, until there is no
 * more. A page of it that fails to arrive leaves what is there.
 */
test('the bookings list goes on to the oldest stay as it is scrolled', async ({ browser, baseURL }) => {
  const page = await consolePage(browser, baseURL!)
  const all = Array.from({ length: 450 }, (_, i) => ({
    code: `BH-${String(i + 1).padStart(6, '0')}`,
    status: 'confirmed',
    checkin: '2026-03-01',
    checkout: '2026-03-03',
    nights: 2,
    guests: 2,
    rooms: 'Rose Chamber',
    guestName: `Guest ${i + 1}`,
    guestEmail: 'guest@example.com',
    totalCents: 30000,
    paidCents: 30000,
    outstandingCents: 0,
  }))
  let dropNext = false
  await page.route(/\/api\/admin\/bookings\?/, async (route) => {
    if (dropNext) {
      dropNext = false
      await route.abort()
      return
    }
    const limit = Number(new URL(route.request().url()).searchParams.get('limit'))
    await route.fulfill({ json: all.slice(0, limit) })
  })

  await page.goto('/admin/bookings')
  await expect(page.getByRole('link', { name: 'Guest 200', exact: true })).toBeAttached()
  await expect(page.getByRole('link', { name: 'Guest 201', exact: true })).toHaveCount(0)

  // The connection drops on the way: what was there stays, and coming back to
  // the bottom asks again.
  dropNext = true
  await page.getByRole('link', { name: 'Guest 200', exact: true }).scrollIntoViewIfNeeded()
  await expect(page.getByRole('alert')).toBeVisible()
  await expect(page.getByRole('link', { name: 'Guest 1', exact: true })).toBeAttached()
  await page.getByRole('link', { name: 'Guest 1', exact: true }).scrollIntoViewIfNeeded()
  await page.getByRole('link', { name: 'Guest 200', exact: true }).scrollIntoViewIfNeeded()
  await expect(page.getByRole('link', { name: 'Guest 400', exact: true })).toBeAttached()

  await page.getByRole('link', { name: 'Guest 400', exact: true }).scrollIntoViewIfNeeded()
  await expect(page.getByRole('link', { name: 'Guest 450', exact: true })).toBeAttached()
  await expect(page.getByText('Loading bookings…')).toHaveCount(0)

  await page.context().close()
})

/**
 * A block for next March, picked with this year still in the box, went into
 * last March: the inn stayed on sale and the screen said it was blocked.
 */
test('the block form does not offer days that are over', async ({ browser, baseURL }) => {
  const page = await consolePage(browser, baseURL!)
  await page.goto('/admin/calendar')

  const from = page.getByLabel('First night blocked')
  const to = page.getByLabel('Back on sale')
  // Both open on the first dates that can be blocked: today, and tomorrow.
  expect(await from.inputValue()).toMatch(/^\d{4}-\d\d-\d\d$/)
  await expect(from).toHaveAttribute('min', await from.inputValue())
  await expect(to).toHaveAttribute('min', await to.inputValue())
  await page.context().close()
})
