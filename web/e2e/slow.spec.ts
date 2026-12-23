import { expect, test, type Browser, type Locator, type Page, type PlaywrightWorkerArgs } from '@playwright/test'
import { Client } from 'pg'

import { paidStay } from './support/booked'
import { ALL, answered, Complaints, LATE, late, lostBefore, strike, together, wait, wrong } from './support/faults'
import { databaseURL } from './support/owner'
import { at, told, visitors } from './support/screen'
import { stayFor, staySearch } from './support/window'

/**
 * The site on a bad connection.
 *
 * One request at a time has something go wrong with it once (support/faults.ts):
 * ten seconds late, lost before it reached the inn, lost on the way back after
 * the inn had acted on it, refused with a 500, with a proxy's page of HTML,
 * with "slow down", or with nothing at all. After each, the page must
 *
 * - still be a page: never blank, and never a sentence written for a machine;
 * - say nothing untrue: that nothing is free, that nothing was cancelled, that
 *   a payment did not go through, when all that failed was the asking;
 * - offer a way on where the person is in the middle of something;
 * - have done the thing at most once, however many times it is pressed.
 *
 * What is wrong is collected and reported together, grouped by complaint, so
 * one run says all of it.
 */

// The list is complete the first time, and each entry is made fresh.
test.describe.configure({ retries: 0 })

const PHONE = { width: 390, height: 844 }
const visit = visitors(95)

let db: Client

test.beforeAll(async () => {
  db = new Client({ connectionString: databaseURL() })
  await db.connect()
})

test.afterAll(async () => {
  await db?.end()
})

async function count(sql: string, values: unknown[]): Promise<number> {
  const { rows } = await db.query<{ n: string }>(sql, values)
  return Number(rows[0].n)
}

/** Refunds sent or waiting to be sent for a booking. */
const refunds = (code: string) =>
  count(
    `SELECT (SELECT count(*) FROM payments p JOIN bookings b ON b.id = p.booking_id
              WHERE b.code = $1 AND p.kind = 'refund')
          + (SELECT count(*) FROM jobs WHERE kind = 'payment.refund' AND payload::text LIKE '%' || $1 || '%') AS n`,
    [code],
  )

const alert = (page: Page) => page.locator('main').getByRole('alert').first()

async function freshHold(
  playwright: PlaywrightWorkerArgs['playwright'],
  baseURL: string,
  offset: number,
  visitor: string,
): Promise<{ code: string; payToken: string }> {
  const stay = stayFor(offset, 2)
  await db.query('DELETE FROM bookings WHERE checkin = $1', [stay.checkin])
  const api = await playwright.request.newContext({ baseURL, extraHTTPHeaders: { 'X-Forwarded-For': visitor } })
  try {
    const rooms = (await (await api.get('/api/rooms')).json()) as { slug: string }[]
    const made = await api.post('/api/bookings', {
      data: {
        roomSlug: rooms[0].slug,
        checkin: stay.checkin,
        checkout: stay.checkout,
        guests: 2,
        guest: { name: 'E2E Slow', email: 'slow@example.test', phone: '603 555 0105' },
        acceptedPolicies: true,
      },
    })
    expect(made.ok(), await made.text()).toBeTruthy()
    return (await made.json()) as { code: string; payToken: string }
  } finally {
    await api.dispose()
  }
}

type Read = {
  name: string
  path: string
  /** The one request that goes wrong. */
  asks: string
  method?: string
  /** What the page shows when it has its answer. */
  shown: (page: Page) => Locator
  /** What it must not say when it has not. */
  untrue?: RegExp
  /**
   * The person is in the middle of something, or has been told to try again,
   * so there has to be something on the page that does: found by its name.
   */
  again?: RegExp
}

async function read(browser: Browser, baseURL: string, reads: Read[]): Promise<string[]> {
  const heard = new Complaints()
  const all = reads.flatMap((r) => ALL.map((fault) => ({ r, fault })))
  await together(all, async ({ r, fault }) => {
    const where = `${r.name}, ${fault.name}`
    const page = await visit(browser, baseURL, PHONE)
    page.setDefaultTimeout(8000)
    try {
      await strike(page, r.method ?? 'GET', r.asks, fault)
      await page.goto(r.path)

      if (fault === late) {
        // Two seconds in, somebody is looking at this.
        await page.waitForTimeout(2000)
        for (const w of await wrong(page)) heard.add(`while waiting, ${w}`, where)
        const said = (await page.locator('main').innerText()).match(r.untrue ?? /$^/)
        if (said) heard.add(`while waiting, untrue: “${said[0]}”`, where)
        await expect(r.shown(page)).toBeVisible({ timeout: LATE + 5000 })
        return
      }

      // Either the page got over it, or it says something about it.
      const outcome = r.shown(page).or(page.getByRole('alert')).first()
      await outcome.waitFor({ timeout: 8000 }).catch(() => heard.add('neither the page nor a word about why', where))
      await page.waitForTimeout(300)
      for (const w of await wrong(page)) heard.add(w, where)
      const main = page.locator('main')
      const said = (await main.count()) ? (await main.innerText()).match(r.untrue ?? /$^/) : null
      if (said) heard.add(`untrue: “${said[0]}”`, where)

      if (await r.shown(page).isVisible()) return

      if (r.again) {
        // Back to the booking is as good: it is where the way on is.
        if (await main.getByRole('link', { name: 'See your booking' }).isVisible()) return
        const press = main
          .getByRole('button', { name: r.again })
          .or(main.getByRole('link', { name: r.again }))
          .first()
        if (!(await press.isVisible())) {
          heard.add('nothing on the page tries again', where)
        } else {
          await press.click()
          await r
            .shown(page)
            .waitFor({ timeout: 5000 })
            .catch(() => heard.add('pressing it again does nothing', where))
          if (await r.shown(page).isVisible()) return
        }
      }

      // Whatever else, the next load is a good one.
      await page.reload()
      await expect(r.shown(page)).toBeVisible()
    } catch (err) {
      heard.add(`did not recover: ${(err as Error).message.split('\n')[0]}`, where)
    } finally {
      await page.context().close()
    }
  })
  return heard.list()
}

const AGAIN = /try again|check again/i

test('every page of the booking journey survives its request going wrong', async ({ browser, baseURL, playwright }) => {
  test.setTimeout(300_000)
  const paid = await paidStay(playwright, baseURL!, 7, '10.95.250.1')
  const hold = await freshHold(playwright, baseURL!, 4, '10.95.250.2')
  const free = staySearch(stayFor(14, 2))
  const manage = `/booking/${paid.code}?t=${encodeURIComponent(paid.token)}`

  const found = await read(browser, baseURL!, [
    {
      name: 'home',
      path: '/',
      asks: '/api/copy/home',
      shown: (page) => page.getByRole('button', { name: 'Search' }),
    },
    {
      name: 'rooms',
      path: '/rooms',
      asks: '/api/rooms',
      shown: (page) => page.getByText(/^Sleeps \d/).first(),
    },
    {
      name: 'search',
      path: `/search?${free}`,
      asks: '/api/availability',
      shown: (page) => page.getByRole('heading', { name: /rooms? available/ }),
      untrue: /Nothing available/,
      // The button a guest told to try again will press.
      again: /^Search$/,
    },
    {
      name: 'a room',
      path: `/rooms/${paid.slug}?${free}`,
      asks: `/api/rooms/${paid.slug}`,
      shown: (page) => page.getByRole('link', { name: 'Book this room' }),
      untrue: /Not available|could not find/,
      again: AGAIN,
    },
    {
      name: 'confirm',
      path: `/book/${paid.slug}?${free}`,
      asks: `/api/rooms/${paid.slug}`,
      shown: (page) => page.getByRole('button', { name: 'Hold this room' }),
      untrue: /no longer available|already started/,
      again: AGAIN,
    },
    {
      name: 'the hold',
      path: `/bookings/${hold.code}`,
      asks: `/api/bookings/${hold.code}`,
      shown: (page) => page.getByRole('link', { name: /^Pay / }),
      untrue: /run out|expired|could not find/,
      again: AGAIN,
    },
    {
      name: 'pay',
      path: `/bookings/${hold.code}/pay?t=${encodeURIComponent(hold.payToken)}`,
      asks: `/api/bookings/${hold.code}/payment-intent`,
      method: 'POST',
      shown: (page) => page.getByRole('button', { name: 'Pretend the card was accepted' }),
      untrue: /run out|expired|not valid/,
      again: AGAIN,
    },
    {
      // The guest's card has just been charged. Of all pages this one should
      // keep asking by itself.
      name: 'back from paying',
      path: `/bookings/${paid.code}?redirect_status=succeeded`,
      asks: `/api/bookings/${paid.code}`,
      shown: (page) => page.getByText(/Your stay is confirmed/),
      untrue: /not charged|nothing has been charged|run out/i,
      again: AGAIN,
    },
    {
      name: 'manage',
      path: manage,
      asks: `/api/bookings/${paid.code}/manage`,
      shown: (page) => page.getByRole('button', { name: 'Cancel this booking' }),
      untrue: /has been cancelled|not valid|expired/,
      again: AGAIN,
    },
  ])
  expect(found).toEqual([])
})

test('the calendar can be asked again after it fails to load', async ({ browser, baseURL }) => {
  test.setTimeout(120_000)
  const heard = new Complaints()
  await together(ALL, async (fault) => {
    const page = await visit(browser, baseURL!, PHONE)
    page.setDefaultTimeout(8000)
    try {
      await strike(page, 'GET', '/api/calendar', fault)
      await page.goto('/')
      const dates = page.getByRole('button', { name: /^Dates/ })
      await dates.click()
      const day = page.locator('button[data-date][aria-disabled="false"]').first()
      const grid = page.locator('button[data-date]').first()
      if (fault === late) {
        await expect(page.getByRole('status').filter({ hasText: 'Loading…' })).toBeVisible()
      } else {
        await grid.or(page.getByRole('alert')).first().waitFor()
        for (const w of await wrong(page)) heard.add(w, `calendar, ${fault.name}`)
        if ((await page.locator('main').innerText()).includes('Nothing is available')) {
          heard.add('untrue: “Nothing is available”', `calendar, ${fault.name}`)
        }
        await dates.click()
        await dates.click()
      }
      // A day of this month or the next, whatever today is.
      await grid.waitFor({ timeout: LATE + 5000 })
      if ((await day.count()) === 0) await page.getByRole('button', { name: 'Next month' }).click()
      await expect(day).toBeVisible()
    } catch (err) {
      heard.add(`did not recover: ${(err as Error).message.split('\n')[0]}`, `calendar, ${fault.name}`)
    } finally {
      await page.context().close()
    }
  })
  expect(heard.list()).toEqual([])
})

/**
 * The policies page falls back to the wording the site came with for a section
 * the owner has not written. A section the owner *has* written and the page
 * could not fetch is not that: showing the shipped terms in its place tells a
 * guest, on the page they are asked to agree to, terms the inn does not have.
 */
test('the policies never show the shipped terms in place of the inn’s own', async ({ browser, baseURL }) => {
  const heard = new Complaints()
  const own = 'Cancelling\nCancel more than 21 days before you arrive and you are refunded in full.'
  await together([lostBefore, ...answered], async (fault) => {
    const page = await visit(browser, baseURL!, PHONE)
    await told(page, '/api/copy/policies-cancelling', (c) => ({ ...c, written: true, body: own }))
    await page.goto('/policies')
    await expect(page.getByText(/more than 21 days/)).toBeVisible()

    await strike(page, 'GET', '/api/copy/policies-cancelling', fault)
    await page.reload()
    await expect(page.getByText(/^Loading/)).toHaveCount(0)
    await page.waitForTimeout(300)
    if (/Cancel more than \d+ days? before you arrive/.test(await page.locator('main').innerText())) {
      const said = (await page.locator('main').innerText()).match(/Cancel more than \d+ days?/)![0]
      if (!said.includes('21')) heard.add(`untrue: “${said}”`, `policies, ${fault.name}`)
    }
    for (const w of await wrong(page)) heard.add(w, `policies, ${fault.name}`)

    // Only that one request failed, so asking again is all it takes.
    await page.getByRole('button', { name: 'Try again' }).click()
    await expect(page.getByText(/more than 21 days/)).toBeVisible()
    await page.context().close()
  })
  expect(heard.list()).toEqual([])
})

test('a room is held once, whatever happens to the request', async ({ browser, baseURL, request }) => {
  test.setTimeout(180_000)
  const heard = new Complaints()
  const stay = stayFor(2, 2)
  const rooms = (await (await request.get('/api/rooms')).json()) as { slug: string; maxOccupancy: number }[]
  await db.query('DELETE FROM bookings WHERE checkin = $1', [stay.checkin])

  // A room each, so they can all be tried at once.
  expect(rooms.length).toBeGreaterThanOrEqual(ALL.length)
  await together(ALL.map((fault, i) => ({ fault, slug: rooms[i].slug })), async ({ fault, slug }) => {
    const where = `hold, ${fault.name}`
    const page = await visit(browser, baseURL!, PHONE)
    page.setDefaultTimeout(8000)
    try {
      await strike(page, 'POST', '/api/bookings', fault)
      await page.goto(`/book/${slug}?${staySearch(stay)}`)
      await page.getByLabel('Name').fill('E2E Slow')
      await page.getByLabel('Email').fill('slow@example.test')
      await page.getByLabel('Phone').fill('603 555 0105')
      await page.getByRole('checkbox').check()
      await page.getByRole('button', { name: 'Hold this room' }).click()

      const isHeld = page.getByRole('heading', { name: 'Your room is held' })
      if (fault === late) {
        await expect(page.getByRole('button', { name: 'Holding the room…' })).toBeDisabled()
        await page.waitForTimeout(2000)
        for (const w of await wrong(page)) heard.add(`while waiting, ${w}`, where)
        await expect(isHeld).toBeVisible({ timeout: LATE + 5000 })
      } else {
        await expect(alert(page)).toBeVisible()
        for (const w of await wrong(page)) heard.add(w, where)
        if (await isHeld.isVisible()) heard.add('untrue: “Your room is held”', where)
        if ((await page.getByLabel('Name').inputValue()) !== 'E2E Slow') heard.add('what was typed is gone', where)

        await page.getByRole('button', { name: 'Hold this room' }).click()
        // Theirs, or the way back to it. Not "no longer available" about a
        // room nobody but this guest is holding.
        const theirs = isHeld.or(page.getByRole('link', { name: 'Go to your booking' })).first()
        const lost = page.getByRole('heading', { name: 'That room is no longer available' })
        await theirs.or(lost).first().waitFor()
        if (await lost.isVisible()) heard.add('the guest is shut out by their own hold', where)
      }
    } catch (err) {
      heard.add(`stopped: ${(err as Error).message.split('\n')[0]}`, where)
    } finally {
      await page.context().close()
    }
    const holds = await count(
      `SELECT count(*) AS n FROM bookings b JOIN booking_rooms br ON br.booking_id = b.id
         JOIN rooms r ON r.id = br.room_id
        WHERE b.checkin = $1 AND r.slug = $2`,
      [stay.checkin, slug],
    )
    if (holds !== 1) heard.add(`held ${holds} times`, where)
  })
  await db.query('DELETE FROM bookings WHERE checkin = $1', [stay.checkin])
  expect(heard.list()).toEqual([])
})

/**
 * Stripe's own script is the slowest thing on the pay page, and on a phone in
 * the mountains it can be ten seconds behind the page. What is there meanwhile
 * must not be a dead grey button under an empty space.
 */
test('the pay page says so while the card form is on its way', async ({ browser, baseURL, playwright }) => {
  const hold = await freshHold(playwright, baseURL!, 4, '10.95.250.3')
  const page = await visit(browser, baseURL!, PHONE)
  await page.route(at(`/api/bookings/${hold.code}/payment-intent`), (route) =>
    route.fulfill({
      json: { clientSecret: 'pi_e2e_secret_e2e', publishableKey: 'pk_test_e2e', amountCents: 1000, devPayment: false },
    }),
  )
  await page.route('https://js.stripe.com/**', async (route) => {
    await wait(LATE)
    await route.abort().catch(() => {})
  })
  await page.goto(`/bookings/${hold.code}/pay?t=${encodeURIComponent(hold.payToken)}`)
  await expect(page.getByRole('heading', { name: 'Payment', level: 1 })).toBeVisible()
  await page.waitForTimeout(2000)
  await expect(page.getByRole('button', { name: 'Pay and confirm' })).toBeDisabled()
  const waiting = page.getByRole('status').filter({ hasText: /Loading/ })
  expect.soft(await waiting.isVisible(), 'a word that the card form is loading').toBe(true)

  await expect(page.getByText(/The card form did not load/)).toBeVisible({ timeout: LATE + 5000 })
  await expect(page.getByRole('button', { name: 'Try again' })).toBeVisible()
  await page.context().close()
})

/**
 * Stripe has the money and the inn cannot be reached to ask. The page goes on
 * asking, and when it stops says the true thing.
 */
test('back from paying, a page that cannot reach the inn never says it failed', async ({ browser, baseURL, playwright }) => {
  test.setTimeout(90_000)
  const hold = await freshHold(playwright, baseURL!, 4, '10.95.250.4')
  const page = await visit(browser, baseURL!, PHONE)
  let asked = 0
  await page.route(at(`/api/bookings/${hold.code}`), async (route) => {
    asked += 1
    if (asked === 1) return route.fallback()
    if (asked % 3 === 0) return route.abort('connectionreset')
    return route.fulfill({ status: 502, contentType: 'text/html', body: '<h1>Bad Gateway</h1>' })
  })
  await page.goto(`/bookings/${hold.code}?redirect_status=succeeded`)
  await expect(page.getByText('Payment received. Confirming your booking…')).toBeVisible()
  await expect(page.getByText(/Your payment went through and we are still finishing/)).toBeVisible({ timeout: 40_000 })
  await expect(page.getByRole('alert')).toHaveCount(0)
  await expect(page.getByRole('link', { name: /^Pay / })).toHaveCount(0)
  expect(asked).toBeGreaterThan(5)
  await page.context().close()
})

test('a guest’s cancellation happens once and is told as it is', async ({ browser, baseURL, playwright }) => {
  test.setTimeout(240_000)
  const heard = new Complaints()
  // One stay after another: each is the same nights of the same room.
  for (const [i, fault] of ALL.entries()) {
    const where = `cancel, ${fault.name}`
    const paid = await paidStay(playwright, baseURL!, 7, `10.95.251.${i + 1}`)
    const page = await visit(browser, baseURL!, PHONE)
    page.setDefaultTimeout(8000)
    try {
      await strike(page, 'POST', `/api/bookings/${paid.code}/cancel`, fault)
      // After a press the page may read the stay again. Slowly, so that what it
      // says meanwhile is there to be seen.
      let reads = 0
      await page.route(at(`/api/bookings/${paid.code}/manage`), async (route) => {
        reads += 1
        if (reads > 1) await wait(2500)
        await route.fallback().catch(() => {})
      })
      await page.goto(`/booking/${paid.code}?t=${encodeURIComponent(paid.token)}`)
      await page.getByRole('button', { name: 'Cancel this booking' }).click()
      const yes = page.getByRole('button', { name: /^Yes, cancel and refund/ })
      await yes.click()

      const done = page
        .getByText(/Your booking is cancelled\.|This booking has been cancelled/)
        .first()
      if (fault === late) {
        await expect(page.getByRole('button', { name: 'Cancelling…' })).toBeDisabled()
        await expect(done).toBeVisible({ timeout: LATE + 5000 })
      } else {
        await done.or(alert(page)).first().waitFor()
        for (const w of await wrong(page)) heard.add(w, where)
        const cancelled = (await count(`SELECT count(*) AS n FROM bookings WHERE code = $1 AND status = 'cancelled'`, [paid.code])) === 1
        const text = await page.locator('main').innerText()
        if (!cancelled && /booking is cancelled|has been cancelled|Download cancellation record/.test(text)) {
          heard.add('untrue: says it is cancelled', where)
        }

        // Again, as they were told to.
        if (!(await done.isVisible())) {
          if (await yes.isVisible()) await yes.click()
          else await page.getByRole('button', { name: 'Cancel this booking' }).click().then(() => yes.click())
          await page.waitForTimeout(1000)
          if (cancelled && (await page.getByText(/Nothing has been cancelled/).isVisible())) {
            heard.add('untrue: “Nothing has been cancelled”', where)
          }
          await done.waitFor()
        }
      }
    } catch (err) {
      heard.add(`stopped: ${(err as Error).message.split('\n')[0]}`, where)
    } finally {
      await page.context().close()
    }
    // Its job goes a moment after the refund it sent is written down.
    let sent = await refunds(paid.code)
    for (let i = 0; i < 20 && sent !== 1; i++) {
      await wait(250)
      sent = await refunds(paid.code)
    }
    if (sent !== 1) heard.add(`refunded ${sent} times`, where)
  }
  expect(heard.list()).toEqual([])
})
