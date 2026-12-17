import { expect, test, type Browser, type Page } from '@playwright/test'

import { paidStay, type Paid } from './support/booked'
import { openConsole } from './support/owner'
import { stayFor, staySearch } from './support/window'

/**
 * Nothing on any page or console screen is wider than the screen it is on.
 *
 * A page that scrolls sideways on a phone is one whose right-hand edge — the
 * price, the button, the end of every sentence — is off the screen until
 * somebody thinks to swipe. Four widths: the narrowest phone still sold, the
 * common one, a tablet held upright, and a laptop.
 *
 * Set SHOTS to a directory to keep a full-page picture of every one, for
 * looking at by eye.
 */

const WIDTHS = [320, 375, 768, 1280] as const

let owner: Awaited<ReturnType<typeof openConsole>>
let booked: Paid

test.beforeAll(async ({ playwright, baseURL }) => {
  owner = await openConsole()
  booked = await paidStay(playwright, baseURL!, 10, '10.93.0.1')
})

test.afterAll(async () => {
  await owner?.close()
})

let visitor = 0

async function visit(browser: Browser, baseURL: string, width: number, signedIn: boolean): Promise<Page> {
  visitor += 1
  const context = await browser.newContext({
    baseURL,
    viewport: { width, height: 800 },
    extraHTTPHeaders: { 'X-Forwarded-For': `10.93.${Math.floor(visitor / 250) % 250}.${(visitor % 250) + 1}` },
    locale: 'en-US',
    timezoneId: 'America/New_York',
  })
  if (signedIn) await owner.signIn(context, baseURL)
  const origin = new URL(baseURL).origin
  await context.route(
    (url) => url.origin !== origin,
    (route) => route.abort(),
  )
  return context.newPage()
}

/** Everything wider than the viewport, named well enough to find. */
async function overflow(page: Page): Promise<string[]> {
  return page.evaluate(() => {
    const limit = document.documentElement.clientWidth
    if (document.documentElement.scrollWidth <= limit) return []
    const out: string[] = []
    for (const el of document.querySelectorAll<HTMLElement>('body *')) {
      const box = el.getBoundingClientRect()
      if (box.right > limit + 0.5 && box.width > 0) {
        // Inside something that scrolls on its own, such as the calendar's grid,
        // is that thing's business.
        let scroller: HTMLElement | null = el.parentElement
        let contained = false
        while (scroller && scroller !== document.body) {
          const style = getComputedStyle(scroller)
          if (/(auto|scroll|hidden|clip)/.test(style.overflowX)) contained = true
          scroller = scroller.parentElement
        }
        if (!contained) {
          out.push(`${el.tagName.toLowerCase()}.${el.className}`.slice(0, 120) + ` → ${Math.round(box.right)}px`)
        }
      }
    }
    return out.length ? out.slice(0, 5) : [`document is ${document.documentElement.scrollWidth}px`]
  })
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
    `/admin/bookings/${booked.code}/collect`,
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

async function check(browser: Browser, baseURL: string, width: number, path: string, signedIn: boolean) {
  const page = await visit(browser, baseURL, width, signedIn)
  await page.goto(path)
  await page.waitForLoadState('networkidle')
  await expect(page.getByRole('status').filter({ hasText: /^Loading\b/ })).toHaveCount(0)
  const found = (await overflow(page)).map((f) => `${width}px ${path}: ${f}`)
  if (process.env.SHOTS) {
    const name = `${width}-${signedIn ? 'console' : 'guest'}${path.replace(/[^a-z0-9]+/gi, '_')}`.slice(0, 120)
    await page.screenshot({ path: `${process.env.SHOTS}/${name}.png`, fullPage: true })
  }
  await page.context().close()
  return found
}

test('no guest page is wider than the screen', async ({ browser, baseURL }) => {
  test.setTimeout(180_000)
  const found: string[] = []
  for (const width of WIDTHS) {
    for (const path of guestPages()) found.push(...(await check(browser, baseURL!, width, path, false)))
  }
  expect(found).toEqual([])
})

test('no console screen is wider than the screen', async ({ browser, baseURL }) => {
  test.setTimeout(180_000)
  const found: string[] = []
  for (const width of WIDTHS) {
    for (const path of ['/admin/today', '/admin/enroll']) {
      found.push(...(await check(browser, baseURL!, width, path, false)))
    }
    for (const path of consoleScreens()) found.push(...(await check(browser, baseURL!, width, path, true)))
  }
  expect(found).toEqual([])
})
