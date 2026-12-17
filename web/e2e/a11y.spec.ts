import { createHmac } from 'node:crypto'

import AxeBuilder from '@axe-core/playwright'
import { expect, test, type Browser, type Page } from '@playwright/test'
import { Client } from 'pg'

import { databaseURL, openConsole } from './support/owner'
import { stayFor, staySearch } from './support/window'

/**
 * Whether a person who cannot see the screen, or cannot use a mouse, can use
 * the site and the console.
 *
 * Two halves. The first runs axe over every guest page and every console
 * screen, at a phone's width and a laptop's, and fails on anything axe rates
 * serious or critical: a control with no name, text too faint to read, a field
 * nobody can tell the purpose of. The second walks the few things axe cannot
 * judge, because they only happen when somebody presses a key.
 *
 * Moderate and minor findings are not failures, except for the landmark rules
 * in HELD below. The rest are matters of judgement that a page of the owner's
 * own words can trip without anything being wrong.
 */

const WIDTHS = [
  { name: 'phone', width: 390, height: 844 },
  { name: 'laptop', width: 1280, height: 800 },
] as const

/**
 * Moderate rules held all the same, because each was broken once and is cheap
 * to keep fixed: a screen reader lists a page's landmarks to move between, and
 * two called just "navigation", or a screen with none, is a list that does not
 * help (A11Y-4).
 */
const HELD = new Set(['landmark-unique', 'landmark-one-main', 'region'])

/**
 * Each browser context is a different visitor to the rate limiter, which counts
 * by address. A sweep this size is several hundred reads, and one address
 * making them is exactly what the limiter is there to stop. The server is run
 * with BEHIND_PROXY so it believes this header (playwright.config.ts).
 */
let visitor = 0
function nextVisitor(): Record<string, string> {
  visitor += 1
  return { 'X-Forwarded-For': `10.91.${Math.floor(visitor / 250) % 250}.${(visitor % 250) + 1}` }
}

/** The manage link a confirmation email carries, signed the way the server signs it. */
function manageToken(code: string): string {
  const exp = Math.floor(Date.now() / 1000 + 3600).toString(36)
  const mac = createHmac('sha256', 'e2e-not-a-secret')
    .update(code.toUpperCase())
    .update(Buffer.from([0]))
    .update(exp)
    .digest('base64url')
  return `${exp}.${mac}`
}

/** A stay that is booked and paid, for the pages a guest only sees afterwards. */
type Booked = { code: string; token: string; slug: string; guestId: string }
let booked: Booked
let owner: Awaited<ReturnType<typeof openConsole>>

test.beforeAll(async ({ playwright, baseURL }) => {
  owner = await openConsole()

  // Playwright starts this again in a new worker after a test fails, and the
  // stay from the first time is still there; booking it twice would be
  // refused. So the one already made is used when there is one.
  const stay = stayFor(13, 2)
  const db = new Client({ connectionString: databaseURL() })
  await db.connect()
  const findIt = () =>
    db.query<{ code: string; guest_id: string; slug: string }>(
      `SELECT b.code, b.guest_id, r.slug
         FROM bookings b
         JOIN booking_rooms br ON br.booking_id = b.id
         JOIN rooms r ON r.id = br.room_id
        WHERE b.checkin = $1 AND b.status = 'confirmed'
        LIMIT 1`,
      [stay.checkin],
    )

  const api = await playwright.request.newContext({ baseURL, extraHTTPHeaders: nextVisitor() })
  try {
    if ((await findIt()).rows.length === 0) {
      const rooms = (await (await api.get('/api/rooms')).json()) as { slug: string }[]
      const made = await api.post('/api/bookings', {
        data: {
          roomSlug: rooms[0].slug,
          checkin: stay.checkin,
          checkout: stay.checkout,
          guests: 2,
          guest: { name: 'E2E Reader', email: 'reader@example.test', phone: '603 555 0102' },
          acceptedPolicies: true,
        },
      })
      expect(made.ok(), await made.text()).toBeTruthy()
      const { code, payToken } = (await made.json()) as { code: string; payToken: string }

      const intent = `/api/bookings/${code}/payment-intent?t=${encodeURIComponent(payToken)}`
      const opened = await api.post(intent, { data: {} })
      expect(opened.ok(), await opened.text()).toBeTruthy()
      expect((await api.post(`/api/dev/pay/${code}`, { data: {} })).ok()).toBeTruthy()
      await expect
        .poll(async () => {
          const b = (await (await api.get(`/api/bookings/${code}`)).json()) as { status: string }
          return b.status
        })
        .toBe('confirmed')
    }

    const { code, guest_id, slug } = (await findIt()).rows[0]
    booked = { code, token: manageToken(code), slug, guestId: guest_id }
  } finally {
    await api.dispose()
    await db.end()
  }
})

test.afterAll(async () => {
  await owner?.close()
})

/** A fresh visitor at the given width, signed in to the console if asked. */
async function visit(
  browser: Browser,
  baseURL: string,
  size: (typeof WIDTHS)[number],
  opts: { console?: boolean } = {},
): Promise<Page> {
  const context = await browser.newContext({
    baseURL,
    viewport: { width: size.width, height: size.height },
    extraHTTPHeaders: nextVisitor(),
    locale: 'en-US',
    timezoneId: 'America/New_York',
  })
  if (opts.console) await owner.signIn(context, baseURL)
  // Only the server under test. The map on the about page is somebody else's
  // site, and a test that waits on it is a test of their uptime.
  const origin = new URL(baseURL).origin
  await context.route(
    (url) => url.origin !== origin,
    (route) => route.abort(),
  )
  return context.newPage()
}

/** Until the page has drawn what it is going to draw. */
async function settle(page: Page) {
  await page.waitForLoadState('networkidle')
  await expect(page.getByRole('status').filter({ hasText: /^Loading\b/ })).toHaveCount(0)
}

/** axe's findings that fail this suite, as lines a person can act on. */
async function failures(page: Page): Promise<string[]> {
  const result = await new AxeBuilder({ page })
    .withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa', 'wcag22aa', 'best-practice'])
    .analyze()
  return result.violations
    .filter((v) => v.impact === 'serious' || v.impact === 'critical' || HELD.has(v.id))
    .map((v) => `${v.id} (${v.impact}): ${v.help} — ${v.nodes.map((n) => n.target.join(' ')).join(', ')}`)
}

function guestPages(): string[] {
  const stay = stayFor(14, 2)
  return [
    '/',
    '/rooms',
    `/rooms/${booked.slug}`,
    `/search?${staySearch(stay)}`,
    `/book/${booked.slug}?${staySearch(stay)}`,
    '/restaurant',
    '/events',
    '/local-area',
    '/about',
    '/policies',
    `/bookings/${booked.code}`,
    `/booking/${booked.code}?t=${encodeURIComponent(booked.token)}`,
    '/no-such-page',
  ]
}

function consoleScreens(): string[] {
  return [
    '/admin/today',
    '/admin/bookings',
    '/admin/bookings/new',
    `/admin/bookings/${booked.code}`,
    '/admin/calendar',
    `/admin/guests/${booked.guestId}`,
    '/admin/rates',
    '/admin/rooms',
    '/admin/menu',
    '/admin/events',
    '/admin/inquiries',
    '/admin/pages',
    '/admin/email',
    '/admin/settings',
    '/admin/account',
  ]
}

for (const size of WIDTHS) {
  test(`every guest page passes axe on a ${size.name}`, async ({ browser, baseURL }) => {
    test.setTimeout(120_000)
    const found: string[] = []
    for (const path of guestPages()) {
      const page = await visit(browser, baseURL!, size)
      await page.goto(path)
      await settle(page)
      found.push(...(await failures(page)).map((f) => `${path}: ${f}`))
      await page.context().close()
    }
    expect(found).toEqual([])
  })

  test(`every console screen passes axe on a ${size.name}`, async ({ browser, baseURL }) => {
    test.setTimeout(120_000)
    const found: string[] = []

    // The two a visitor without a session meets: the sign-in in place of the
    // screen, and an enrollment link with nothing on it.
    for (const path of ['/admin/today', '/admin/enroll']) {
      const page = await visit(browser, baseURL!, size)
      await page.goto(path)
      await settle(page)
      found.push(...(await failures(page)).map((f) => `${path} (signed out): ${f}`))
      await page.context().close()
    }

    for (const path of consoleScreens()) {
      const page = await visit(browser, baseURL!, size, { console: true })
      await page.goto(path)
      await settle(page)
      // Signed in, or this is the sign-in screen four times over.
      await expect(page.getByRole('button', { name: 'Sign out', exact: true })).toBeVisible()
      found.push(...(await failures(page)).map((f) => `${path}: ${f}`))
      await page.context().close()
    }
    expect(found).toEqual([])
  })
}

// ---------------------------------------------------------------------------
// The keyboard
// ---------------------------------------------------------------------------

/**
 * Presses a button from the keyboard and says where the focus went.
 *
 * Enter, not click(): a click moves the focus itself, which is the thing under
 * test.
 */
async function pressEnterOn(page: Page, name: string) {
  const button = page.getByRole('button', { name, exact: true })
  await button.focus()
  await page.keyboard.press('Enter')
}

async function focused(page: Page): Promise<string> {
  return page.evaluate(() => {
    const el = document.activeElement
    return el && el !== document.body ? (el.textContent ?? '').trim() : 'the page itself'
  })
}

/**
 * Every two-step confirmation replaces the button that was pressed. Focus was
 * on it, so it fell to the page: a screen reader announced nothing, and the
 * next Tab started from the top (A11Y-1). Now it lands on the way back, and
 * the way back returns it to the button that asked.
 */
test('a confirmation keeps the focus on its own buttons', async ({ browser, baseURL }) => {
  const steps: [string, boolean, string, string, ((page: Page) => Promise<void>)?][] = [
    // [path, console, ask, keep, what to do first]
    [`/booking/${booked.code}?t=${encodeURIComponent(booked.token)}`, false, 'Cancel this booking', 'Keep my booking'],
    [`/admin/bookings/${booked.code}`, true, 'Cancel this stay', 'Keep the booking'],
    [`/admin/bookings/${booked.code}`, true, 'Send this back', 'Not now', (page) => page.getByLabel('How much?').fill('10')],
    ['/admin/account', true, 'Sign out every phone', 'Cancel'],
    ['/admin/rates', true, 'Delete this season', 'Keep it', (page) => page.getByRole('button', { name: 'Edit' }).first().click()],
  ]
  for (const [path, signedIn, ask, keep, prepare] of steps) {
    const page = await visit(browser, baseURL!, WIDTHS[1], { console: signedIn })
    await page.goto(path)
    await settle(page)
    await prepare?.(page)

    await pressEnterOn(page, ask)
    await expect.poll(() => focused(page), `${path}: after "${ask}"`).toBe(keep)

    await page.keyboard.press('Enter')
    await expect.poll(() => focused(page), `${path}: after "${keep}"`).toBe(ask)
    await page.context().close()
  }
})

/**
 * The home page's calendar floats over the page below it. Tabbing out of it
 * left it open, and the focus went on to links it was covering, so a sighted
 * keyboard user could not see where they were (A11Y-3). Leaving the form now
 * closes it, as a click outside it always has.
 */
test('tabbing out of the floating calendar closes it', async ({ browser, baseURL }) => {
  for (const size of WIDTHS) {
    const page = await visit(browser, baseURL!, size)
    await page.goto('/')
    await settle(page)

    const dates = page.getByRole('button', { name: /Dates/ }).first()
    await dates.focus()
    await page.keyboard.press('Enter')
    await expect(dates).toHaveAttribute('aria-expanded', 'true')
    await expect(page.getByRole('button', { name: 'Next month' })).toBeVisible()

    // Out the far side: from a day, through the calendar's own buttons, to
    // the first link after the form. The form holds only buttons and fields.
    for (let i = 0; i < 12; i++) {
      await page.keyboard.press('Tab')
      if (await page.evaluate(() => document.activeElement?.tagName === 'A')) break
    }
    expect(await page.evaluate(() => document.activeElement?.tagName)).toBe('A')
    await expect(dates, `${size.name}`).toHaveAttribute('aria-expanded', 'false')
    await expect(page.getByRole('button', { name: 'Next month' })).toHaveCount(0)
    await page.context().close()
  }
})

/**
 * The console's up and down buttons move an entry and should go with it, so
 * pressing one again moves it again. They stayed where they were, on whatever
 * entry had arrived there, or fell to the page (A11Y-2).
 *
 * Nothing here is saved: both lists are drafts until their own button.
 */
test('a moved entry keeps the focus on its move button', async ({ browser, baseURL }) => {
  const lists: [string, string, string][] = [
    // [screen, add, move down]
    ['/admin/menu', 'Add a course', 'Move this course down'],
    ['/admin/pages', 'Add a place', 'Move this place down'],
  ]
  for (const [path, add, down] of lists) {
    const page = await visit(browser, baseURL!, WIDTHS[1], { console: true })
    await page.goto(path)
    await settle(page)

    // At least two entries, whatever the database already has.
    const downs = page.getByRole('button', { name: down, exact: true })
    while ((await downs.count()) < 2) await page.getByRole('button', { name: add }).click()

    await downs.nth(0).focus()
    await page.keyboard.press('Enter')
    await expect
      .poll(
        () =>
          page.evaluate(
            (label) =>
              Array.from(document.querySelectorAll(`button[aria-label="${label}"]`)).indexOf(
                document.activeElement as Element,
              ),
            down,
          ),
        path,
      )
      .toBe(1)
    await page.context().close()
  }
})

// ---------------------------------------------------------------------------
// What a screen reader is told without asking
// ---------------------------------------------------------------------------

/**
 * A hold on the first room for this test's own nights, cleared first, since a
 * retry would otherwise find its own hold from the first attempt.
 */
async function freshHold(
  playwright: import('@playwright/test').PlaywrightWorkerArgs['playwright'],
  baseURL: string,
  offset: number,
) {
  const stay = stayFor(offset, 2)
  const db = new Client({ connectionString: databaseURL() })
  await db.connect()
  await db.query('DELETE FROM bookings WHERE checkin = $1', [stay.checkin])

  const api = await playwright.request.newContext({ baseURL, extraHTTPHeaders: nextVisitor() })
  const rooms = (await (await api.get('/api/rooms')).json()) as { slug: string }[]
  const made = await api.post('/api/bookings', {
    data: {
      roomSlug: rooms[0].slug,
      checkin: stay.checkin,
      checkout: stay.checkout,
      guests: 2,
      guest: { name: 'E2E Listener', email: 'listener@example.test', phone: '603 555 0103' },
      acceptedPolicies: true,
    },
  })
  expect(made.ok(), await made.text()).toBeTruthy()
  // The payment token is what the hold's answer hands the guest's browser,
  // and opening a payment needs it (SEC-3).
  const { code, payToken } = (await made.json()) as { code: string; payToken: string }
  return { code, payToken, api, db }
}

/**
 * Back from paying, the page says "Payment received. Confirming your
 * booking…" and then, when the webhook lands, that the stay is confirmed. The
 * second sentence replaced the first in a plain paragraph, so a guest who
 * cannot see the screen was never told (A11Y-9). Both are now in one status
 * region, which is there before the change and so is read out when it
 * happens.
 */
test('the confirmation after paying is announced', async ({ browser, baseURL, playwright }) => {
  const { code, payToken, api, db } = await freshHold(playwright, baseURL!, 11)
  try {
    const page = await visit(browser, baseURL!, WIDTHS[0])
    await page.goto(`/bookings/${code}?redirect_status=succeeded`)

    const status = page.getByRole('status').filter({ hasText: 'Payment received' })
    await expect(status).toBeVisible()
    const region = await status.elementHandle()

    const intent = `/api/bookings/${code}/payment-intent?t=${encodeURIComponent(payToken)}`
    const opened = await api.post(intent, { data: {} })
    expect(opened.ok(), await opened.text()).toBeTruthy()
    expect((await api.post(`/api/dev/pay/${code}`, { data: {} })).ok()).toBeTruthy()

    // The same element, now saying the stay is confirmed.
    await expect
      .poll(() => region!.evaluate((el) => el.isConnected && el.textContent), { timeout: 35_000 })
      .toContain('Your stay is confirmed')
    await page.context().close()
  } finally {
    await api.dispose()
    await db.end()
  }
})

/**
 * The countdown is not read out as it ticks, rightly, but the moment it runs
 * out is: the note that the hold has gone replaces it as an alert (A11Y-9).
 */
test('a hold running out is announced', async ({ browser, baseURL, playwright }) => {
  const { code, api, db } = await freshHold(playwright, baseURL!, 12)
  try {
    // Seconds left rather than the minutes a hold is given.
    await db.query(
      `UPDATE room_occupancy SET expires_at = now() + interval '6 seconds'
        WHERE booking_id = (SELECT id FROM bookings WHERE code = $1)`,
      [code],
    )
    const page = await visit(browser, baseURL!, WIDTHS[0])
    await page.goto(`/bookings/${code}`)
    await expect(page.getByText(/We are holding this room for you/)).toBeVisible()
    await expect(page.getByRole('alert')).toHaveText(/Your hold has run out/, { timeout: 10_000 })
    await page.context().close()
  } finally {
    await api.dispose()
    await db.end()
  }
})
