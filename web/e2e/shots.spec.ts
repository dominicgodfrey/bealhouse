import {
  expect,
  request as playwrightRequest,
  test,
  type APIRequestContext,
  type Browser,
  type Page,
} from '@playwright/test'
import { createHash, createHmac, randomBytes } from 'node:crypto'
import { appendFileSync, existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { Client } from 'pg'

import { stayFor, staySearch } from './support/window'

/**
 * Screenshots of every screen, for a design review. Not a test of anything.
 *
 * Run on its own (`SHOTS=1 npx playwright test e2e/shots.spec.ts`, or the shots
 * workflow), it writes full-page PNGs to web/shots/<viewport>/ for a phone and a
 * laptop, photographs the rendered emails into web/shots/email/, and lists
 * every file — and anything that could not be taken — in web/shots/INDEX.txt.
 *
 * **Tolerant by design.** Every picture is its own step: one that fails is
 * written down and the run carries on, and a flow that breaks partway marks the
 * rest of that flow skipped rather than taking later screens with it. Only the
 * last test fails, and only to make a run with missing pictures visible.
 *
 * **The console is reached without weakening its gate.** A session row is
 * written straight into the database the server reads, exactly as a passkey
 * sign-in would leave one (a SHA-256 of 32 random bytes; the cookie carries the
 * bytes), and the cookie is handed to the browser. Nothing in the application
 * changes.
 *
 * **Rate limits.** The server limits by client address, and a run this size
 * would trip the booking allowance (five holds, then one every six minutes)
 * and the payment one. Every page and API call says it comes from its own
 * address in X-Forwarded-For, which the server believes only with
 * BEHIND_PROXY=true — the shots workflow sets it for its own throwaway server.
 * Run by hand without it, the header is ignored and everything shares one
 * bucket, so expect 429s past the first few holds.
 *
 * (The first version gave each caller its own 127.0.0.x origin instead. That
 * does nothing: Linux sends to any 127/8 address from 127.0.0.1, so the server
 * saw one client throughout.)
 *
 * Bookings are made in the e2e window (support/window.ts), offsets 2 to 13, so
 * the global cleanup clears them. When CI is set it also books a few stays
 * around today so the console's Today and Calendar screens have something on
 * them; that is for the throwaway CI database only.
 */

// Only from the shots workflow (or by hand with SHOTS=1): the ordinary e2e run
// picks up every spec, and this one books a dozen rooms and takes minutes.
test.skip(!process.env.SHOTS, 'screenshots are taken only with SHOTS=1')

test.describe.configure({ retries: 0 })

const OUT = fileURLToPath(new URL('../shots/', import.meta.url))
const EMAIL_HTML = process.env.EMAIL_SHOTS_DIR
  ? path.resolve(process.env.EMAIL_SHOTS_DIR)
  : path.join(OUT, 'email-html')

const DATABASE_URL =
  process.env.DATABASE_URL ??
  'postgres://bealhouse:bealhouse@localhost:5432/bealhouse?sslmode=disable'

/** The same value playwright.config.ts gives the server. */
const LINK_SECRET = process.env.BOOKING_LINK_SECRET ?? 'e2e-not-a-secret'

const BASE = new URL(process.env.E2E_BASE_URL ?? 'http://127.0.0.1:8099')

const VIEWPORTS = [
  {
    name: 'phone',
    options: {
      viewport: { width: 390, height: 844 },
      deviceScaleFactor: 2,
      isMobile: true,
      hasTouch: true,
    },
  },
  {
    name: 'laptop',
    options: {
      viewport: { width: 1440, height: 900 },
      deviceScaleFactor: 1,
      isMobile: false,
      hasTouch: false,
    },
  },
] as const

type Viewport = (typeof VIEWPORTS)[number]

// ---------------------------------------------------------------------------
// Bookkeeping
// ---------------------------------------------------------------------------

type Result = { file: string; status: 'ok' | 'FAIL' | 'SKIP'; note?: string }

const results: Result[] = []

function record(result: Result) {
  results.push(result)
  // Also on disk as it happens, so a run killed partway still says how far it got.
  mkdirSync(OUT, { recursive: true })
  appendFileSync(path.join(OUT, 'results.jsonl'), JSON.stringify(result) + '\n')
}

function message(err: unknown): string {
  const text = (err instanceof Error ? err.message : String(err))
    // Colour codes, which the INDEX shows as noise.
    .replace(/\u001b\[[0-9;]*m/g, '')
  // Playwright's messages end in a call log; what comes before it says what
  // happened, including the line that matters most often — a strict-mode
  // violation, which reads as "not visible" if only the first two are kept.
  const lines = text.split('\n').map((l) => l.trim()).filter(Boolean)
  const end = lines.findIndex((l) => /^Call log:?$/.test(l))
  return (end === -1 ? lines : lines.slice(0, end)).slice(0, 5).join(' / ').slice(0, 500)
}

/**
 * A sequence of steps where each depends on the last. The first failure is
 * recorded and every later step is recorded as skipped instead of attempted.
 */
class Chain {
  broken: string | null = null

  async step(file: string, fn: () => Promise<void>) {
    if (this.broken) {
      record({ file, status: 'SKIP', note: `after ${this.broken}` })
      return
    }
    try {
      await fn()
      record({ file, status: 'ok' })
    } catch (err) {
      this.broken = file
      record({ file, status: 'FAIL', note: message(err) })
    }
  }
}

/** One independent step. */
async function attempt(file: string, fn: () => Promise<void>) {
  await new Chain().step(file, fn)
}

// ---------------------------------------------------------------------------
// Addresses
// ---------------------------------------------------------------------------

let clientNumber = 0

/**
 * A fresh client address for each caller, so each has its own rate-limit
 * bucket on a server started with BEHIND_PROXY=true. A private range, so it is
 * never mistaken for a real visitor in a log.
 */
function nextClient(): Record<string, string> {
  clientNumber += 1
  const third = Math.floor(clientNumber / 250) % 250
  return { 'X-Forwarded-For': `10.77.${third}.${(clientNumber % 250) + 1}` }
}

/** Today at the inn, which is what the console means by today. */
function innToday(offsetDays = 0): string {
  const [y, m, d] = new Intl.DateTimeFormat('en-CA', { timeZone: 'America/New_York' })
    .format(new Date())
    .split('-')
    .map(Number)
  const day = new Date(Date.UTC(y, m - 1, d + offsetDays))
  return day.toISOString().slice(0, 10)
}

/** A manage link token, signed the way internal/booking/link.go signs one. */
function manageToken(code: string, expiresInSeconds: number): string {
  const exp = Math.floor(Date.now() / 1000 + expiresInSeconds).toString(36)
  const mac = createHmac('sha256', LINK_SECRET)
    .update(code.trim().toUpperCase())
    .update(Buffer.from([0]))
    .update(exp)
    .digest('base64url')
  return `${exp}.${mac}`
}

// ---------------------------------------------------------------------------
// Pages
// ---------------------------------------------------------------------------

type Session = { token: string } | null

let session: Session = null

async function withPage(
  browser: Browser,
  vp: Viewport,
  fn: (page: Page) => Promise<void>,
  opts: { admin?: boolean } = {},
) {
  const origin = BASE.origin
  const context = await browser.newContext({
    ...vp.options,
    baseURL: origin,
    extraHTTPHeaders: nextClient(),
    locale: 'en-US',
    timezoneId: 'America/New_York',
  })
  context.setDefaultTimeout(15_000)
  context.setDefaultNavigationTimeout(30_000)
  if (opts.admin) {
    if (!session) throw new Error('no console session (see the seed step)')
    await context.addCookies([
      {
        name: 'bh_admin',
        value: session.token,
        domain: new URL(origin).hostname,
        path: '/api/admin',
        httpOnly: true,
        secure: false,
        sameSite: 'Strict',
      },
    ])
  }
  try {
    await fn(await context.newPage())
  } finally {
    await context.close().catch(() => {})
  }
}

/**
 * Waits for a screen to finish arriving: the network quiet, no "Loading …"
 * placeholder left, the webfonts in, and lazy images scrolled into view.
 */
async function settle(page: Page, opts: { scroll?: boolean } = {}) {
  await page.waitForLoadState('networkidle', { timeout: 15_000 }).catch(() => {})
  await page
    .waitForFunction(
      () =>
        !Array.from(document.querySelectorAll('[role="status"]')).some((el) =>
          /^Loading\b/.test(el.textContent?.trim() ?? ''),
        ),
      null,
      { timeout: 15_000 },
    )
    .catch(() => {})
  await page.evaluate(() => document.fonts.ready).catch(() => {})
  if (opts.scroll !== false) {
    await page
      .evaluate(async () => {
        for (let y = 0; y < document.documentElement.scrollHeight; y += 500) {
          window.scrollTo(0, y)
          await new Promise((resolve) => setTimeout(resolve, 40))
        }
        window.scrollTo(0, 0)
      })
      .catch(() => {})
    await page.waitForLoadState('networkidle', { timeout: 5_000 }).catch(() => {})
  }
  await page.waitForTimeout(300)
}

async function snap(page: Page, file: string, opts: { scroll?: boolean; fullPage?: boolean } = {}) {
  await settle(page, opts)
  const target = path.join(OUT, file)
  mkdirSync(path.dirname(target), { recursive: true })
  await page.screenshot({
    path: target,
    fullPage: opts.fullPage ?? true,
    animations: 'disabled',
    caret: 'hide',
  })
}

/** Goes to a page and photographs it, failing if the server answered 5xx. */
async function visit(page: Page, url: string, file: string, opts: { scroll?: boolean } = {}) {
  const response = await page.goto(url)
  if (response && response.status() >= 500) throw new Error(`${url} answered ${response.status()}`)
  await snap(page, file, opts)
}

// ---------------------------------------------------------------------------
// Seeding
// ---------------------------------------------------------------------------

type Room = { slug: string; name: string; maxOccupancy: number }

type Seeded = {
  rooms: Room[]
  /** A phone booking the guest paid in full from the emailed link. */
  paidInFull?: string
  /** A website booking inside seven days, paid in full at booking (CI only). */
  shortNotice?: string
  /** Deposit paid, then a goodwill refund from the console. */
  refunded?: string
  refundedGuestId?: number
  /** Deposit paid, then cancelled by the guest from the manage link. */
  cancelled?: string
  /** A hold not yet paid, and the room and nights it holds. */
  pending?: { code: string; slug: string; stay: ReturnType<typeof stayFor> }
  /** Phone bookings. */
  phoneOffline?: string
  phoneLink?: string
  /** The only room that sleeps four, taken, so a search for four finds nothing. */
  fullHouse?: ReturnType<typeof stayFor>
  /** A hold under a name and address as long as real ones get. */
  longName?: string
}

/** A real-length name and address, for the layouts that print them. */
const LONG_NAME = 'María Fernanda de los Ángeles Castellanos-Villalobos y Montenegro-Hargreaves'
const LONG_EMAIL = 'maria.fernanda.castellanos-villalobos.montenegro@longfamilyname-example.test'

const seeded: Seeded = { rooms: [] }

async function api(extraHeaders: Record<string, string> = {}): Promise<APIRequestContext> {
  return playwrightRequest.newContext({
    baseURL: BASE.origin,
    extraHTTPHeaders: { ...nextClient(), ...extraHeaders },
  })
}

async function call<T>(
  method: 'GET' | 'POST' | 'PUT',
  url: string,
  body?: unknown,
  headers: Record<string, string> = {},
): Promise<T> {
  const ctx = await api(headers)
  try {
    const res = await ctx.fetch(url, {
      method,
      data: body === undefined ? (method === 'GET' ? undefined : {}) : body,
    })
    const text = await res.text()
    if (!res.ok())
      throw new Error(`${method} ${url} answered ${res.status()}: ${text.slice(0, 200)}`)
    return (text ? JSON.parse(text) : undefined) as T
  } finally {
    await ctx.dispose()
  }
}

const admin = <T>(method: 'GET' | 'POST' | 'PUT', url: string, body?: unknown) =>
  call<T>(method, url, body, { Cookie: `bh_admin=${session?.token ?? ''}` })

async function guestBooking(
  slug: string,
  stay: { checkin: string; checkout: string },
  who: string,
) {
  const made = await call<{ code: string }>('POST', '/api/bookings', {
    roomSlug: slug,
    checkin: stay.checkin,
    checkout: stay.checkout,
    guests: 2,
    guest: {
      name: who,
      email: `${who.toLowerCase().replace(/[^a-z]+/g, '.')}@example.test`,
      phone: '(603) 555-0142',
    },
    acceptedPolicies: true,
  })
  return made.code
}

/**
 * Pays whatever is outstanding, the way the stand-in button does, and waits for
 * the webhook to land: a hold until it is confirmed, a confirmed stay until
 * nothing is owed.
 */
async function pay(code: string) {
  const before = await call<{ status: string }>('GET', `/api/bookings/${code}`)
  await call('POST', `/api/bookings/${code}/payment-intent`)
  await call('POST', `/api/dev/pay/${code}`)
  if (before.status === 'pending') {
    await waitFor(async () => {
      const b = await call<{ status: string }>('GET', `/api/bookings/${code}`)
      return b.status === 'confirmed'
    }, `${code} to be confirmed`)
  } else if (session) {
    await waitFor(async () => {
      const d = await admin<{ stay: { outstandingCents: number } }>(
        'GET',
        `/api/admin/bookings/${code}`,
      )
      return d.stay.outstandingCents === 0
    }, `${code} to be paid up`)
  }
}

async function waitFor(check: () => Promise<boolean>, what: string, ms = 20_000) {
  const until = Date.now() + ms
  while (Date.now() < until) {
    if (await check().catch(() => false)) return
    await new Promise((resolve) => setTimeout(resolve, 500))
  }
  throw new Error(`timed out waiting for ${what}`)
}

/** The owner's account and a live session for it, written as a sign-in would. */
async function openSession(): Promise<string> {
  const client = new Client({ connectionString: DATABASE_URL })
  await client.connect()
  try {
    let created = false
    let { rows } = await client.query<{ id: string }>('SELECT id FROM users ORDER BY id LIMIT 1')
    if (rows.length === 0) {
      // The name `bealhouse enroll` gives the one shared account.
      ;({ rows } = await client.query<{ id: string }>(
        'INSERT INTO users (handle, name) VALUES ($1, $2) RETURNING id',
        [randomBytes(64), 'The Beal House'],
      ))
      created = true
    }
    const userId = rows[0].id

    // Two phones on a brand-new account, so the Phones screen has a list to
    // show. Never added to an account that has real ones.
    let passkeyId: Buffer | null = null
    if (created) {
      for (const label of ['Kitchen iPhone', 'Front desk iPad']) {
        const id = randomBytes(32)
        passkeyId ??= id
        await client.query(
          `INSERT INTO user_passkeys (id, user_id, label, credential, last_used_at)
           VALUES ($1, $2, $3, '{}'::jsonb, now() - interval '2 hours')`,
          [id, userId, label],
        )
      }
    } else {
      const keys = await client.query<{ id: Buffer }>(
        'SELECT id FROM user_passkeys WHERE user_id = $1 ORDER BY created_at LIMIT 1',
        [userId],
      )
      passkeyId = keys.rows[0]?.id ?? null
    }

    const raw = randomBytes(32)
    await client.query(
      `INSERT INTO user_sessions (token_hash, user_id, passkey_id, expires_at, user_agent)
       VALUES ($1, $2, $3, now() + interval '1 day', $4)`,
      [
        createHash('sha256').update(raw).digest(),
        userId,
        passkeyId,
        'Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1',
      ],
    )
    return raw.toString('base64url')
  } finally {
    await client.end().catch(() => {})
  }
}

// ---------------------------------------------------------------------------
// The run
// ---------------------------------------------------------------------------

test('seed', async () => {
  test.setTimeout(240_000)

  for (const dir of ['phone', 'laptop', 'email'])
    rmSync(path.join(OUT, dir), { recursive: true, force: true })
  rmSync(path.join(OUT, 'results.jsonl'), { force: true })
  rmSync(path.join(OUT, 'INDEX.txt'), { force: true })

  await attempt('seed: rooms', async () => {
    const rooms = await call<Room[] | { rooms: Room[] }>('GET', '/api/rooms')
    seeded.rooms = Array.isArray(rooms) ? rooms : rooms.rooms
    if (seeded.rooms.length === 0) throw new Error('no rooms; did the seed load?')
  })
  const slug = (i: number) => seeded.rooms[i % Math.max(seeded.rooms.length, 1)]?.slug ?? ''

  await attempt('seed: console session', async () => {
    session = { token: await openSession() }
    await admin('GET', '/api/admin/me')
  })

  // Bookings a guest made, at different points in their life.
  // In full, which a website booking this far out never is at booking: the
  // deposit is taken now and the balance by the T-7 job. A phone booking paid
  // from its emailed link is the way a stay out here is settled outright.
  await attempt('seed: phone booking paid in full by its link', async () => {
    if (!session) throw new Error('no session')
    const stay = stayFor(4)
    const made = await admin<{ code: string }>('POST', '/api/admin/bookings', {
      roomSlug: slug(0),
      checkin: stay.checkin,
      checkout: stay.checkout,
      guests: 2,
      name: 'Margaret Ellison',
      email: 'margaret.ellison@example.test',
      phone: '(603) 555-0124',
      payment: 'link',
    })
    await pay(made.code)
    seeded.paidInFull = made.code
  })

  await attempt('seed: booking with a goodwill refund', async () => {
    const code = await guestBooking(slug(1), stayFor(5), 'Daniel Okafor')
    await pay(code)
    seeded.refunded = code
    if (session) {
      await admin('POST', `/api/admin/bookings/${code}/refund`, { amountCents: 2500 })
      const detail = await admin<{ stay: { guestId?: number } }>(
        'GET',
        `/api/admin/bookings/${code}`,
      )
      seeded.refundedGuestId = detail.stay.guestId
      if (seeded.refundedGuestId) {
        await admin('POST', `/api/admin/guests/${seeded.refundedGuestId}/notes`, {
          body: 'Celebrating an anniversary. Asked for a quiet room and a late breakfast on Sunday.',
        })
      }
    }
  })

  await attempt('seed: booking cancelled by the guest', async () => {
    const code = await guestBooking(slug(2), stayFor(6), 'Priya Raman')
    await pay(code)
    const token = manageToken(code, 3600)
    const managed = await call<{ refund: { refundCents: number } }>(
      'GET',
      `/api/bookings/${code}/manage?t=${encodeURIComponent(token)}`,
    )
    await call('POST', `/api/bookings/${code}/cancel?t=${encodeURIComponent(token)}`, {
      refundCents: managed.refund.refundCents,
    })
    seeded.cancelled = code
  })

  await attempt('seed: a hold under a long name', async () => {
    const made = await call<{ code: string }>('POST', '/api/bookings', {
      roomSlug: slug(6),
      checkin: stayFor(12).checkin,
      checkout: stayFor(12).checkout,
      guests: 2,
      guest: { name: LONG_NAME, email: LONG_EMAIL, phone: '+1 (603) 555-0199 ext. 4417' },
      acceptedPolicies: true,
    })
    seeded.longName = made.code
  })

  await attempt('seed: a hold not yet paid', async () => {
    const stay = stayFor(9)
    const code = await guestBooking(slug(3), stay, 'Tomás Herrera')
    seeded.pending = { code, slug: slug(3), stay }
  })

  // Bookings the owner took on the phone.
  await attempt('seed: phone booking, settled at the inn', async () => {
    if (!session) throw new Error('no session')
    const stay = stayFor(7)
    const made = await admin<{ code: string }>('POST', '/api/admin/bookings', {
      roomSlug: slug(4),
      checkin: stay.checkin,
      checkout: stay.checkout,
      guests: 2,
      name: 'Ruth Calloway',
      email: 'ruth.calloway@example.test',
      phone: '(802) 555-0117',
      payment: 'offline',
    })
    seeded.phoneOffline = made.code
  })

  await attempt('seed: phone booking, paid by emailed link', async () => {
    if (!session) throw new Error('no session')
    const stay = stayFor(10)
    const made = await admin<{ code: string }>('POST', '/api/admin/bookings', {
      roomSlug: slug(5),
      checkin: stay.checkin,
      checkout: stay.checkout,
      guests: 1,
      name: 'Walter Brennan-Hughes',
      email: 'w.brennan.hughes@example.test',
      phone: '(617) 555-0190',
      payment: 'link',
    })
    seeded.phoneLink = made.code
  })

  await attempt('seed: the only room for four, taken', async () => {
    if (!session) throw new Error('no session')
    const big = seeded.rooms.filter((r) => r.maxOccupancy >= 4)
    if (big.length !== 1) throw new Error(`expected one room for four, found ${big.length}`)
    const stay = stayFor(8)
    await admin('POST', '/api/admin/bookings', {
      roomSlug: big[0].slug,
      checkin: stay.checkin,
      checkout: stay.checkout,
      guests: 4,
      name: 'The Lindqvist family',
      email: 'lindqvist@example.test',
      phone: '(603) 555-0163',
      payment: 'offline',
    })
    seeded.fullHouse = stay
  })

  await attempt('seed: inquiries', async () => {
    await call('POST', '/api/inquiries', {
      kind: 'event',
      name: 'Hannah Whitcomb',
      email: 'hannah.whitcomb@example.test',
      phone: '(603) 555-0175',
      eventDate: innToday(75),
      partySize: 40,
      message:
        'We are planning a rehearsal dinner for about forty people in the spring. Could we use the dining room and the garden, and is there a menu for groups?',
      website: '',
    })
    await call('POST', '/api/inquiries', {
      kind: 'contact',
      name: 'Gordon Pike',
      email: 'gpike@example.test',
      message: 'Is there parking for a car with a bike rack on the roof?',
      website: '',
    })
  })

  // Events, only where there are none, so a run against a development
  // database does not overwrite anything the owner typed.
  await attempt('seed: events', async () => {
    if (!session) throw new Error('no session')
    const existing = await admin<unknown[]>('GET', '/api/admin/events')
    if (existing.length > 0) return
    await admin('PUT', '/api/admin/events', [
      {
        title: 'Harvest dinner',
        happensOn: innToday(40),
        description:
          'Four courses from the farms around Littleton, served at one long table. Seats are limited; call the inn to reserve.',
        published: true,
        photos: [],
      },
      {
        title: 'New Year’s Eve at the inn',
        happensOn: innToday(30),
        description: 'A late supper, music in the parlour, and the porch for midnight.',
        published: true,
        photos: [],
      },
      {
        title: 'Spring wine tasting (draft)',
        description: 'Not announced yet.',
        published: false,
        photos: [],
      },
    ])
  })

  // Around today, so Today and the Calendar have something on them. CI only:
  // the e2e cleanup does not reach these dates, and a development database
  // should not be left with them.
  if (process.env.CI) {
    await attempt('seed: arrivals today and tomorrow', async () => {
      if (!session) throw new Error('no session')
      await admin('POST', '/api/admin/bookings', {
        roomSlug: slug(2),
        checkin: innToday(0),
        checkout: innToday(2),
        guests: 2,
        name: 'Eleanor Vance',
        email: 'eleanor.vance@example.test',
        phone: '(603) 555-0101',
        payment: 'offline',
      })
      await admin('POST', '/api/admin/bookings', {
        roomSlug: slug(5),
        checkin: innToday(1),
        checkout: innToday(4),
        guests: 1,
        name: 'Arthur Penhaligon',
        email: 'arthur.p@example.test',
        phone: '(207) 555-0133',
        payment: 'link',
      })
    })

    await attempt('seed: a guest booking next week, paid', async () => {
      const code = await guestBooking(
        slug(0),
        { checkin: innToday(3), checkout: innToday(6) },
        'Celia Marsh',
      )
      await pay(code)
      seeded.shortNotice = code
    })

    await attempt('seed: a room blocked for painting', async () => {
      if (!session) throw new Error('no session')
      const grid = await admin<{ rooms: { id: number; slug: string }[] }>(
        'GET',
        '/api/admin/calendar',
      )
      const room = grid.rooms.find((r) => r.slug === slug(6)) ?? grid.rooms[grid.rooms.length - 1]
      await admin('POST', '/api/admin/blocks', {
        roomId: room.id,
        from: innToday(5),
        to: innToday(8),
        reason: 'Painting the bathroom',
      })
    })
  }
})

for (const vp of VIEWPORTS) {
  test(`guest screens, ${vp.name}`, async ({ browser }) => {
    test.setTimeout(900_000)
    const at = (name: string) => `${vp.name}/${name}.png`
    const one = (file: string, fn: (page: Page) => Promise<void>) =>
      attempt(file, () => withPage(browser, vp, fn))

    await one(at('01-home'), (page) => visit(page, '/', at('01-home')))

    await one(at('02-home-datepicker-open'), async (page) => {
      await page.goto('/')
      await settle(page)
      await page.getByRole('button', { name: /Dates/ }).first().click()
      await expect(page.getByRole('button', { name: 'Next month' })).toBeVisible()
      await snap(page, at('02-home-datepicker-open'), { scroll: false })

      // A check-in chosen, waiting for the check-out.
      const day = page.locator('button[aria-pressed][aria-disabled="false"]').nth(8)
      if (await day.count()) {
        await day.click()
        await snap(page, at('03-home-datepicker-checkin-chosen'), { scroll: false })
        record({ file: at('03-home-datepicker-checkin-chosen'), status: 'ok' })
      } else {
        record({
          file: at('03-home-datepicker-checkin-chosen'),
          status: 'SKIP',
          note: 'no selectable day showing',
        })
      }
    })

    await one(at('04-rooms'), (page) => visit(page, '/rooms', at('04-rooms')))

    for (const [i, room] of seeded.rooms.slice(0, 3).entries()) {
      const file = at(`05-room-${i + 1}-${room.slug}`)
      await one(file, (page) => visit(page, `/rooms/${room.slug}`, file))
    }

    await one(at('06-search-no-dates'), (page) => visit(page, '/search', at('06-search-no-dates')))

    await one(at('07-search-results'), (page) =>
      visit(page, `/search?${staySearch(stayFor(11))}`, at('07-search-results')),
    )

    await one(at('08-search-no-results'), async (page) => {
      if (!seeded.fullHouse) throw new Error('the full-house booking was not seeded')
      await visit(page, `/search?${staySearch(seeded.fullHouse, 4)}`, at('08-search-no-results'))
      await expect(
        page.getByRole('heading', { name: 'Nothing available for those dates' }),
      ).toBeVisible()
    })

    // The picker opens on the month of the check-in and browses only twelve
    // months ahead. The e2e window is ~600 days out, so a search there opens
    // the picker past its own last month: the Next arrow hidden (disabled:
    // invisible) and every day greyed, which is why "Next month" was "not
    // visible" here. The ordinary shot uses dates six weeks out, which only
    // reads availability and books nothing; 09b keeps the far-out case.
    const soon = { checkin: innToday(45), checkout: innToday(48) }
    await one(at('09-search-datepicker-open'), async (page) => {
      await page.goto(`/search?${staySearch(soon)}`)
      await settle(page)
      await page.getByRole('button', { name: /^Dates/ }).click()
      await expect(page.getByText(/^Choose your check-(in|out)$/)).toBeVisible()
      await expect(page.getByRole('button', { name: 'Previous month' })).toBeVisible()
      await expect(page.getByRole('button', { name: 'Next month' })).toBeVisible()
      await snap(page, at('09-search-datepicker-open'), { scroll: false })
    })

    await one(at('09b-search-datepicker-past-its-horizon'), async (page) => {
      await page.goto(`/search?${staySearch(stayFor(11))}`)
      await settle(page)
      await page.getByRole('button', { name: /^Dates/ }).click()
      await expect(page.getByText(/^Choose your check-(in|out)$/)).toBeVisible()
      await snap(page, at('09b-search-datepicker-past-its-horizon'), { scroll: false })
    })

    // The booking flow, end to end, in its own nights.
    await withPage(browser, vp, async (page) => {
      const flow = new Chain()
      const stay = stayFor(vp.name === 'phone' ? 2 : 3)
      let code = ''
      let token = ''

      await flow.step(at('10-flow-search'), async () => {
        await page.goto(`/search?${staySearch(stay)}`)
        await expect(page.getByRole('heading', { name: /rooms? available/ })).toBeVisible()
        await snap(page, at('10-flow-search'))
      })
      await flow.step(at('11-flow-room-with-dates'), async () => {
        // As journey.spec.ts does: the first room's name, then wait for its own
        // page before looking for the button. Every result card has a "Book
        // this room" too, and the router navigates in a transition, so asking
        // for it straight after the click found all seven (a strict-mode
        // violation, which the old two-line note showed as "not visible").
        const firstRoom = page.locator('a[href^="/rooms/"]').first()
        const roomName = (await firstRoom.textContent())?.trim() ?? ''
        await firstRoom.click()
        await expect(page).toHaveURL(/\/rooms\/[^/?]+\?/)
        await expect(page.getByRole('heading', { level: 1, name: roomName })).toBeVisible()
        await expect(page.getByRole('link', { name: 'Book this room' })).toBeVisible()
        await snap(page, at('11-flow-room-with-dates'))
      })
      await flow.step(at('12-flow-confirm'), async () => {
        await page.getByRole('link', { name: 'Book this room' }).click()
        await expect(page).toHaveURL(/\/book\//)
        await expect(page.getByRole('heading', { name: 'Confirm your stay' })).toBeVisible()
        await snap(page, at('12-flow-confirm'))
      })
      await flow.step(at('13-flow-confirm-error'), async () => {
        await page.getByLabel('Name').fill('Josephine March')
        await page.getByLabel('Email').fill('jo.march@example.test')
        // Passes the browser's own check and fails the server's: seven digits.
        await page.getByLabel('Phone').fill('n/a')
        await page.getByRole('checkbox').check()
        await page.getByRole('button', { name: 'Hold this room' }).click()
        await expect(page.getByText(/phone number is required/)).toBeVisible()
        await snap(page, at('13-flow-confirm-error'))
      })
      await flow.step(at('14-flow-held'), async () => {
        await page.getByLabel('Phone').fill('(603) 555-0188')
        await page.getByRole('button', { name: 'Hold this room' }).click()
        await expect(page.getByRole('heading', { name: 'Your room is held' })).toBeVisible()
        code = page.url().split('/').pop() ?? ''
        await snap(page, at('14-flow-held'))
      })
      await flow.step(at('15-flow-pay'), async () => {
        await page.getByRole('link', { name: 'Pay and confirm' }).click()
        await expect(page).toHaveURL(/\/pay$/)
        await expect(
          page.getByRole('button', { name: 'Pretend the card was accepted' }),
        ).toBeVisible()
        await snap(page, at('15-flow-pay'))
      })
      await flow.step(at('16-flow-confirmed'), async () => {
        await page.getByRole('button', { name: 'Pretend the card was accepted' }).click()
        await expect(page.getByText('Your stay is confirmed.')).toBeVisible({ timeout: 35_000 })
        await snap(page, at('16-flow-confirmed'))
      })
      await flow.step(at('17-manage-deposit-paid'), async () => {
        token = manageToken(code, 86_400)
        await page.goto(`/booking/${code}?t=${encodeURIComponent(token)}`)
        await expect(page.getByRole('heading', { name: 'Cancel this booking' })).toBeVisible()
        await snap(page, at('17-manage-deposit-paid'))
      })
      await flow.step(at('18-manage-cancel-confirm'), async () => {
        await page.getByRole('button', { name: 'Cancel this booking' }).click()
        await expect(page.getByRole('button', { name: /^Yes, cancel/ })).toBeVisible()
        await snap(page, at('18-manage-cancel-confirm'))
      })
      await flow.step(at('19-manage-just-cancelled'), async () => {
        await page.getByRole('button', { name: /^Yes, cancel/ }).click()
        await expect(page.getByText('Your booking is cancelled.')).toBeVisible()
        await snap(page, at('19-manage-just-cancelled'))
      })
      await flow.step(at('20-held-page-cancelled'), async () => {
        await page.goto(`/bookings/${code}`)
        await snap(page, at('20-held-page-cancelled'))
      })
    }).catch((err) => record({ file: at('10-flow'), status: 'FAIL', note: message(err) }))

    await one(at('21-manage-paid-in-full'), async (page) => {
      if (!seeded.paidInFull) throw new Error('not seeded')
      const code = seeded.paidInFull
      await visit(
        page,
        `/booking/${code}?t=${encodeURIComponent(manageToken(code, 86_400))}`,
        at('21-manage-paid-in-full'),
      )
    })

    if (seeded.shortNotice) {
      const code = seeded.shortNotice
      await one(at('21b-manage-short-notice-paid-in-full'), (page) =>
        visit(
          page,
          `/booking/${code}?t=${encodeURIComponent(manageToken(code, 86_400))}`,
          at('21b-manage-short-notice-paid-in-full'),
        ),
      )
    }

    await one(at('22-manage-cancelled'), async (page) => {
      if (!seeded.cancelled) throw new Error('not seeded')
      const code = seeded.cancelled
      await visit(
        page,
        `/booking/${code}?t=${encodeURIComponent(manageToken(code, 86_400))}`,
        at('22-manage-cancelled'),
      )
    })

    await one(at('23-manage-with-goodwill-refund'), async (page) => {
      if (!seeded.refunded) throw new Error('not seeded')
      const code = seeded.refunded
      await visit(
        page,
        `/booking/${code}?t=${encodeURIComponent(manageToken(code, 86_400))}`,
        at('23-manage-with-goodwill-refund'),
      )
    })

    await one(at('24-manage-link-expired'), async (page) => {
      const code = seeded.paidInFull ?? 'BH-AAAAAA'
      await visit(
        page,
        `/booking/${code}?t=${encodeURIComponent(manageToken(code, -3600))}`,
        at('24-manage-link-expired'),
      )
    })

    // The confirm form filled in with a real-length name, not submitted: how
    // the fields and the summary beside them take it.
    await one(at('12b-confirm-long-name'), async (page) => {
      const room = seeded.rooms[0]
      if (!room) throw new Error('no rooms')
      await page.goto(`/book/${room.slug}?${staySearch(stayFor(13))}`)
      await expect(page.getByRole('heading', { name: 'Confirm your stay' })).toBeVisible()
      await page.getByLabel('Name').fill(LONG_NAME)
      await page.getByLabel('Email').fill(LONG_EMAIL)
      await page.getByLabel('Phone').fill('+1 (603) 555-0199 ext. 4417')
      await page.getByRole('checkbox').check()
      await snap(page, at('12b-confirm-long-name'))
    })

    await one(at('25b-held-long-name'), async (page) => {
      if (!seeded.longName) throw new Error('not seeded')
      await visit(page, `/bookings/${seeded.longName}`, at('25b-held-long-name'))
    })

    // The pay page refusing: a booking with nothing left to pay, and one that
    // was cancelled. Both are a 409 the page turns into a note and a link back.
    await one(at('27-pay-already-paid'), async (page) => {
      if (!seeded.paidInFull) throw new Error('not seeded')
      await page.goto(`/bookings/${seeded.paidInFull}/pay`)
      await expect(page.getByRole('alert')).toBeVisible()
      await snap(page, at('27-pay-already-paid'))
    })

    await one(at('27b-pay-cancelled'), async (page) => {
      if (!seeded.cancelled) throw new Error('not seeded')
      await page.goto(`/bookings/${seeded.cancelled}/pay`)
      await expect(page.getByRole('alert')).toBeVisible()
      await snap(page, at('27b-pay-cancelled'))
    })

    await one(at('25-held-pending'), async (page) => {
      if (!seeded.pending) throw new Error('not seeded')
      await visit(page, `/bookings/${seeded.pending.code}`, at('25-held-pending'))
    })

    await one(at('26-confirm-room-taken'), async (page) => {
      if (!seeded.pending) throw new Error('not seeded')
      const { slug, stay } = seeded.pending
      await visit(page, `/book/${slug}?${staySearch(stay)}`, at('26-confirm-room-taken'))
    })

    await one(at('30-restaurant'), (page) => visit(page, '/restaurant', at('30-restaurant')))
    await one(at('31-events'), (page) => visit(page, '/events', at('31-events')))
    await one(at('32-local-area'), (page) => visit(page, '/local-area', at('32-local-area')))
    await one(at('33-about'), (page) => visit(page, '/about', at('33-about')))
    await one(at('34-policies'), (page) => visit(page, '/policies', at('34-policies')))
    await one(at('35-not-found'), async (page) => {
      await page.goto('/no-such-page')
      await snap(page, at('35-not-found'))
    })
  })
}

for (const vp of VIEWPORTS) {
  test(`console screens, ${vp.name}`, async ({ browser }) => {
    test.setTimeout(900_000)
    const at = (name: string) => `${vp.name}/${name}.png`
    const screen = (name: string, url: string, check?: (page: Page) => Promise<void>) =>
      attempt(at(name), () =>
        withPage(
          browser,
          vp,
          async (page) => {
            await page.goto(url)
            // Signed in: the console's tabs, not the passkey prompt.
            await expect(
              page.getByRole('link', { name: 'Bookings', exact: true }).first(),
            ).toBeVisible()
            if (check) await check(page)
            await snap(page, at(name))
          },
          { admin: true },
        ),
      )

    await attempt(at('48-console-sign-in'), () =>
      withPage(browser, vp, (page) => visit(page, '/admin/today', at('48-console-sign-in'))),
    )
    await attempt(at('49-console-enroll-no-invitation'), () =>
      withPage(browser, vp, (page) =>
        visit(page, '/admin/enroll', at('49-console-enroll-no-invitation')),
      ),
    )

    await screen('50-today', '/admin/today')
    await screen('51-bookings', '/admin/bookings')
    if (seeded.refunded)
      await screen('52-booking-paid-and-refunded', `/admin/bookings/${seeded.refunded}`)
    if (seeded.paidInFull)
      await screen('53-booking-phone-paid-in-full', `/admin/bookings/${seeded.paidInFull}`)
    if (seeded.cancelled)
      await screen('54-booking-cancelled', `/admin/bookings/${seeded.cancelled}`)
    if (seeded.phoneOffline)
      await screen('55-booking-phone-unpaid', `/admin/bookings/${seeded.phoneOffline}`)
    if (seeded.phoneLink)
      await screen('56-booking-phone-link-sent', `/admin/bookings/${seeded.phoneLink}`)
    if (seeded.pending) await screen('57-booking-held', `/admin/bookings/${seeded.pending.code}`)
    if (seeded.longName)
      await screen('57b-booking-held-long-name', `/admin/bookings/${seeded.longName}`)
    await screen('58-new-phone-booking', '/admin/bookings/new')
    if (seeded.phoneOffline)
      await screen('59-collect-card', `/admin/bookings/${seeded.phoneOffline}/collect`)
    await screen('60-calendar', '/admin/calendar')
    if (seeded.refundedGuestId)
      await screen('61-guest-file', `/admin/guests/${seeded.refundedGuestId}`)
    await screen('62-rates', '/admin/rates')
    await screen('63-rooms', '/admin/rooms')
    await screen('64-menu', '/admin/menu')
    await screen('65-events', '/admin/events')
    await screen('66-inquiries', '/admin/inquiries')
    await screen('67-pages', '/admin/pages')
    await screen('68-email-templates', '/admin/email')
    await screen('69-settings', '/admin/settings')
    await screen('70-account', '/admin/account')

    for (const [name, missing] of [
      ['52-booking-paid-and-refunded', !seeded.refunded],
      ['53-booking-phone-paid-in-full', !seeded.paidInFull],
      ['54-booking-cancelled', !seeded.cancelled],
      ['55-booking-phone-unpaid', !seeded.phoneOffline],
      ['56-booking-phone-link-sent', !seeded.phoneLink],
      ['57-booking-held', !seeded.pending],
      ['57b-booking-held-long-name', !seeded.longName],
      ['59-collect-card', !seeded.phoneOffline],
      ['61-guest-file', !seeded.refundedGuestId],
    ] as const) {
      if (missing) record({ file: at(name), status: 'SKIP', note: 'its booking was not seeded' })
    }
  })
}

test('emails', async ({ browser }) => {
  test.setTimeout(300_000)

  type Entry = { file: string; name: string; variant: string; subject: string }
  let manifest: Entry[] = []
  await attempt('email/manifest.json', async () => {
    const at = path.join(EMAIL_HTML, 'manifest.json')
    if (!existsSync(at)) {
      throw new Error(
        `${at} is missing; run EMAIL_SHOTS_DIR=web/shots/email-html go test -tags shots -run TestWriteEmailShots ./internal/email first`,
      )
    }
    manifest = JSON.parse(readFileSync(at, 'utf8')) as Entry[]
  })

  for (const width of [390, 700]) {
    const context = await browser.newContext({
      viewport: { width, height: 800 },
      deviceScaleFactor: 2,
    })
    context.setDefaultTimeout(15_000)
    try {
      const page = await context.newPage()
      for (const entry of manifest) {
        const file = `email/${entry.file.replace(/\.html$/, '')}-${width}.png`
        await attempt(file, async () => {
          await page.goto(pathToFileURL(path.join(EMAIL_HTML, entry.file)).href)
          await page.waitForLoadState('load')
          const target = path.join(OUT, file)
          mkdirSync(path.dirname(target), { recursive: true })
          await page.screenshot({ path: target, fullPage: true, animations: 'disabled' })
        })
      }
    } finally {
      await context.close().catch(() => {})
    }
  }

  writeFileSync(
    path.join(OUT, 'email', 'SUBJECTS.txt'),
    manifest.map((e) => `${e.file}\t${e.subject}`).join('\n') + '\n',
  )
})

test('index', async () => {
  const lines = [
    `Beal House screenshots, ${new Date().toISOString()}`,
    `Server: ${BASE.origin} (each page from its own X-Forwarded-For)`,
    '',
    ...results.map((r) => `${r.status.padEnd(4)}  ${r.file}${r.note ? `  -- ${r.note}` : ''}`),
    '',
  ]
  const failed = results.filter((r) => r.status !== 'ok')
  lines.push(
    `${results.length - failed.length} ok, ${failed.filter((r) => r.status === 'FAIL').length} failed, ${failed.filter((r) => r.status === 'SKIP').length} skipped`,
  )
  mkdirSync(OUT, { recursive: true })
  writeFileSync(path.join(OUT, 'INDEX.txt'), lines.join('\n') + '\n')

  // The one place this file fails, so a run with holes in it shows red. The
  // artifact is uploaded either way.
  expect(
    failed.filter((r) => r.status === 'FAIL'),
    'see web/shots/INDEX.txt',
  ).toEqual([])
})
