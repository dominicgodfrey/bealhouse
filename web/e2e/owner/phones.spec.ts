import { expect, test, type Page } from '@playwright/test'

import { paidStay, type Paid } from '../support/booked'
import { SCREENS, settle, walk, type State } from '../support/fits'
import { openConsole } from '../support/owner'
import { at, told, visitors } from '../support/screen'
import { stayFor } from '../support/window'

/**
 * Every console screen, in every state it gets into, on the screens people hold.
 *
 * layout.spec.ts opens each address once, with what the seed has in it. This is
 * the states a screen only reaches after something happens (a confirmation
 * open, a card refused, an editor unfolded), with the words and figures a real
 * inn puts in them: a guest with a long name and a longer address, a year's
 * stay, photographs.
 *
 * The long words and the rarer states are put into the server's answers on the
 * way to the browser (`told`), so nothing here is written to the database but
 * one paid stay.
 */

// Every fault is in one list already, and none of it depends on timing.
test.describe.configure({ retries: 0 })

const visit = visitors(96)

let owner: Awaited<ReturnType<typeof openConsole>>
let booked: Paid

test.beforeAll(async ({ playwright, baseURL }) => {
  owner = await openConsole()
  booked = await paidStay(playwright, baseURL!, 6, '10.96.250.1')
})

test.afterAll(async () => {
  await owner?.close()
})

const LONG_ROOM = 'Mrs. Beal’s Grand Two-Bedroom Mountain View Suite'
const LONG_NAME = 'Bartholomew Featherstonehaugh-Cholmondeley'
/** 53 characters with nowhere to break a line. */
const LONG_EMAIL = 'bartholomew.featherstonehaugh@photographystudio.example'
const DEAR = 8_654_321

const photo = '/placeholders/garden-suite.svg'
const pagePhotos = Array.from({ length: 8 }, (_, i) => ({ path: photo, alt: `The inn, picture ${i + 1}` }))

const soon = () => new Date(Date.now() + 14 * 60_000).toISOString()
const gone = () => new Date(Date.now() - 60_000).toISOString()

const button = (name: string | RegExp) => (page: Page) => [page.getByRole('button', { name })]
const link = (name: string | RegExp) => (page: Page) => [page.getByRole('link', { name }).first()]

/** A stay as the console's lists show it, with everything long about it. */
const longStay = (over: any = {}) => ({
  code: booked.code,
  status: 'confirmed',
  checkin: stayFor(6, 2).checkin,
  checkout: stayFor(6, 2).checkout,
  nights: 365,
  guests: 4,
  rooms: LONG_ROOM,
  guestId: Number(booked.guestId),
  guestName: LONG_NAME,
  guestEmail: LONG_EMAIL,
  guestPhone: '+44 20 7946 0958 extension 4021',
  totalCents: DEAR,
  paidCents: 4_694_969,
  outstandingCents: 4_694_969,
  ...over,
})

function detail(change: (d: any) => any) {
  return (page: Page) => told(page, `/api/admin/bookings/${booked.code}`, change)
}

const longDetail = (d: any) => ({
  ...d,
  stay: { ...d.stay, ...longStay() },
  rooms: d.rooms.map((r: any) => ({ ...r, name: LONG_ROOM })),
  refundableCents: 4_694_969,
  payments: [
    ...d.payments,
    { kind: 'balance', status: 'failed', amountCents: 4_694_969, stripeId: `pi_${'3Qx'.repeat(9)}`, at: gone() },
  ],
})

const inquiry = {
  id: 1,
  name: LONG_NAME,
  email: LONG_EMAIL,
  phone: '+44 20 7946 0958 extension 4021',
  eventDate: '2027-10-02',
  partySize: 120,
  message: 'A wedding for 120.\n\nCould we see the rooms first?',
  status: 'new',
  kind: 'event',
  at: '2026-12-01T15:00:00Z',
}

function consoleStates(): State[] {
  const page_ = (path: string) => () => path
  const bookingPage = () => `/admin/bookings/${booked.code}`

  return [
    {
      name: 'today, a full board',
      path: page_('/admin/today'),
      before: (page) =>
        told(page, '/api/admin/today', (b: any) => ({
          ...b,
          arrivals: [longStay({ balanceChargeOn: '2027-05-01' }), longStay({ code: 'BH-TWOTWO', chargeFailed: gone() })],
          departures: [longStay({ code: 'BH-THREE2' })],
          inHouse: [longStay({ code: 'BH-FOUR22' })],
          flagged: 12,
          newInquiries: 34,
        })),
      action: (page) => [page.getByRole('button', { name: 'The day after' })],
    },
    {
      name: 'bookings, searched',
      path: page_('/admin/bookings?q=Bart'),
      before: async (page) => {
        await told(page, '/api/admin/bookings', () =>
          (['confirmed', 'pending', 'cancelled', 'expired'] as const).map((status, i) =>
            longStay({ status, code: `BH-ST8T${i + 2}2` }),
          ),
        )
        await told(page, '/api/admin/guests', () => [
          { id: 1, name: LONG_NAME, email: LONG_EMAIL, phone: '+44 20 7946 0958 extension 4021', stays: 12, lifetimeCents: DEAR, lastCheckout: '2026-10-12', notes: 5 },
        ])
      },
      then: (page) => page.getByRole('button', { name: 'Dates and status' }).click(),
      action: (page) => [page.getByRole('link', { name: 'Take a booking' }), page.getByRole('button', { name: 'From today' })],
    },
    {
      name: 'take a booking, filled in',
      path: page_('/admin/bookings/new'),
      then: async (page) => {
        await page.getByLabel(/^Room/).selectOption({ index: 1 })
        await page.getByLabel(/^Name/).fill(LONG_NAME)
        await page.getByLabel(/^Email/).first().fill(LONG_EMAIL)
        await page.getByLabel(/^Phone/).fill('603 555 0100')
      },
      action: button('Book it'),
    },
    {
      name: 'booking, long and owing',
      path: bookingPage,
      before: detail((d) => ({ ...longDetail(d), collectable: true, stay: { ...longStay({ chargeFailed: gone() }) } })),
      action: (page) => [
        page.getByRole('link', { name: 'Take a card now' }),
        page.getByRole('button', { name: 'Email them a link' }),
        page.getByRole('button', { name: 'Cancel this stay' }),
      ],
    },
    {
      name: 'booking, link sent',
      path: bookingPage,
      before: async (page) => {
        await detail((d) => ({ ...longDetail(d), collectable: true }))(page)
        await page.route(at(`/api/admin/bookings/${booked.code}/request-payment`), (route) =>
          route.fulfill({ status: 202, body: '' }),
        )
      },
      then: async (page) => {
        await page.getByRole('button', { name: 'Email them a link' }).click()
        await expect(page.getByRole('button', { name: 'Send it again' })).toBeVisible()
      },
      action: button('Send it again'),
    },
    {
      name: 'booking, cancelling',
      path: bookingPage,
      before: detail(longDetail),
      then: (page) => page.getByRole('button', { name: 'Cancel this stay' }).click(),
      action: (page) => [
        page.getByRole('button', { name: 'Yes, cancel this stay' }),
        page.getByRole('button', { name: 'Keep the booking' }),
      ],
    },
    {
      name: 'booking, giving money back',
      path: bookingPage,
      before: detail(longDetail),
      then: async (page) => {
        await page.getByLabel('How much?').fill('46949.69')
        await page.getByRole('button', { name: 'Send this back' }).click()
      },
      action: (page) => [
        page.getByRole('button', { name: 'Yes, send it back' }),
        page.getByRole('button', { name: 'Not now' }),
      ],
    },
    {
      name: 'booking, a hold',
      path: bookingPage,
      before: detail((d) => ({
        ...longDetail(d),
        stay: longStay({ status: 'pending', paidCents: 0 }),
        payments: [],
        cancellable: false,
        refundableCents: 0,
        holdExpiresAt: soon(),
      })),
      action: link('All bookings'),
    },
    {
      name: 'taking a card',
      path: () => `${bookingPage()}/collect`,
      before: (page) =>
        page.route(at(`/api/admin/bookings/${booked.code}/collect`), (route) =>
          route.fulfill({ json: { code: booked.code, clientSecret: 'x', publishableKey: '', amountCents: DEAR, devPayment: true } }),
        ),
      action: button('Pretend the card went through'),
    },
    {
      name: 'calendar, full',
      path: page_('/admin/calendar'),
      before: (page) =>
        told(page, '/api/admin/calendar', (g: any) => ({
          ...g,
          rooms: g.rooms.map((r: any, i: number) => ({
            ...r,
            occupancy: [
              { id: i * 2 + 1, roomId: r.id, startsOn: g.from, endsOn: nextDays(g.from, 5), kind: 'booking', source: 'direct', bookingCode: booked.code, guestName: LONG_NAME },
              { id: i * 2 + 2, roomId: r.id, startsOn: nextDays(g.from, 8), endsOn: g.to, kind: 'block', source: 'admin', reason: 'The boiler, and the family over the holidays' },
            ],
          })),
        })),
      then: async (page) => {
        await page.getByLabel(/^Room/).selectOption({ label: 'Every room' })
      },
      action: (page) => [
        page.getByRole('button', { name: 'Take it off sale' }),
        page.getByRole('button', { name: 'Put it back on sale' }).last(),
      ],
    },
    {
      name: 'calendar, some rooms refused',
      path: page_('/admin/calendar'),
      before: (page) =>
        page.route(at('/api/admin/blocks/all'), (route) =>
          route.fulfill({
            json: {
              blocked: [{ roomId: 1, name: 'Blue Room', id: 9 }],
              skipped: [{ roomId: 2, name: LONG_ROOM, kind: 'booking', why: `${LONG_ROOM} is booked by ${LONG_NAME} (${booked.code})` }],
            },
          }),
        ),
      then: async (page) => {
        await page.getByLabel(/^Room/).selectOption({ label: 'Every room' })
        await page.getByRole('button', { name: 'Take it off sale' }).click()
        await expect(page.getByText(/Blocked 1 of 2 rooms/)).toBeVisible()
      },
      action: button('Take it off sale'),
    },
    {
      name: 'a guest’s file',
      path: () => `/admin/guests/${booked.guestId}`,
      before: (page) =>
        told(page, `/api/admin/guests/${booked.guestId}`, (f: any) => ({
          guest: { ...f.guest, name: LONG_NAME, email: LONG_EMAIL, phone: '+44 20 7946 0958 extension 4021', stays: 12, lifetimeCents: DEAR },
          bookings: [longStay(), longStay({ code: 'BH-TWOTWO', status: 'cancelled' })],
          notes: [{ id: 1, body: 'Prefers the back of the house.\nAllergic to feather pillows.', author: 'The Beal House', at: gone() }],
        })),
      then: (page) => page.getByRole('button', { name: 'Delete' }).click(),
      action: button('Yes, delete the note'),
    },
    {
      name: 'rates, editing a season',
      path: page_('/admin/rates'),
      then: async (page) => {
        await page.getByRole('button', { name: 'Edit', exact: true }).first().click()
        await page.getByRole('button', { name: 'What would this change?' }).click()
        await expect(page.getByRole('button', { name: 'What would this change?' })).toBeEnabled()
        await page.getByRole('button', { name: 'Delete this season' }).click()
      },
      action: (page) => [
        page.getByRole('button', { name: 'Save and put on the site' }),
        page.getByRole('button', { name: 'Keep it' }),
      ],
    },
    {
      name: 'rooms, editing one',
      path: page_('/admin/rooms'),
      before: (page) =>
        told(page, '/api/admin/rooms', (rooms: any[]) =>
          rooms.map((r) => ({ ...r, name: LONG_ROOM, photos: pagePhotos.slice(0, 3), isAccessible: true, accessibilityFeatures: ['Ramp'] })),
        ),
      then: (page) => page.getByRole('button', { name: 'Edit', exact: true }).first().click(),
      action: (page) => [
        page.getByRole('button', { name: 'Save this room' }),
        page.getByRole('button', { name: 'Remove this photograph' }).last(),
      ],
    },
    {
      name: 'menu, a course and a dish',
      path: page_('/admin/menu'),
      then: async (page) => {
        await page.getByRole('button', { name: 'Add a course' }).click()
        await page.getByRole('button', { name: 'Add a dish' }).last().click()
        await page.getByRole('button', { name: 'Remove the course' }).last().click()
      },
      action: (page) => [
        page.getByRole('button', { name: 'Publish the menu' }),
        page.getByRole('button', { name: 'Remove the dish' }).last(),
        page.getByRole('button', { name: 'Keep it' }),
      ],
    },
    {
      name: 'events, one with photographs',
      path: page_('/admin/events'),
      before: (page) =>
        told(page, '/api/admin/events', () => [
          { title: 'Harvest dinner with the Littleton Community Chamber Orchestra', happensOn: '2027-10-02', description: 'Dinner.', published: true, photos: pagePhotos.slice(0, 2) },
        ]),
      then: (page) => page.getByRole('button', { name: 'Remove this event' }).click(),
      action: (page) => [
        page.getByRole('button', { name: 'Save events' }),
        page.getByRole('button', { name: /^Yes, remove Harvest/ }),
      ],
    },
    {
      name: 'messages',
      path: page_('/admin/inquiries'),
      before: (page) =>
        told(page, '/api/admin/inquiries', () => [inquiry, { ...inquiry, id: 2, kind: 'contact', status: 'contacted' }]),
      action: (page) => [
        page.getByRole('link', { name: 'Reply by email' }).first(),
        page.getByRole('button', { name: 'Mark answered' }),
      ],
    },
    {
      name: 'pages, editing the policies',
      path: page_('/admin/pages'),
      then: (page) => page.getByRole('button', { name: /^Policies: changing your mind/ }).click(),
      action: (page) => [page.getByRole('button', { name: 'Save', exact: true })],
    },
    {
      name: 'pages, the nearby list',
      path: page_('/admin/pages'),
      before: (page) =>
        told(page, '/api/admin/attractions', () => [
          { name: 'Littleton Conservation Commission Riverwalk', distance: '45 minutes away by car', description: 'A walk.', url: 'https://example.org/' },
        ]),
      action: (page) => [
        page.getByRole('button', { name: 'Remove this place' }),
        page.getByRole('button', { name: 'Save the list' }),
      ],
    },
    {
      name: 'email, editing one with its preview',
      path: page_('/admin/email'),
      then: async (page) => {
        await page.getByRole('button', { name: 'Edit', exact: true }).first().click()
        await page.getByRole('button', { name: 'See what it looks like' }).click()
        await expect(page.getByTitle('What the message looks like')).toBeVisible()
      },
      action: (page) => [
        page.getByRole('button', { name: 'Save', exact: true }),
        page.getByRole('button', { name: 'Close' }),
      ],
    },
    {
      name: 'email, every one open',
      path: page_('/admin/email'),
      then: async (page) => {
        const edit = page.getByRole('button', { name: 'Edit', exact: true })
        while ((await edit.count()) > 0) await edit.first().click()
      },
    },
    { name: 'settings', path: page_('/admin/settings'), action: button('Save settings') },
    {
      name: 'phones, an invitation made',
      path: page_('/admin/account'),
      before: async (page) => {
        await told(page, '/api/admin/passkeys', () => [
          { id: 'a', label: 'Bartholomew’s new telephone, the blue one', createdAt: gone(), lastUsedAt: gone() },
        ])
        await page.route(at('/api/admin/passkeys/invite'), (route) =>
          route.fulfill({
            json: { url: `https://thebealhouse.com/admin/enroll#${'a1B2'.repeat(12)}`, label: 'New phone', expiresAt: soon() },
          }),
        )
      },
      then: async (page) => {
        await page.getByRole('button', { name: 'Create an invitation' }).click()
        await page.getByRole('button', { name: 'Remove this phone' }).click()
      },
      action: (page) => [
        page.getByRole('button', { name: 'Copy the link' }),
        page.getByRole('button', { name: /^Yes, remove/ }),
      ],
    },
  ]
}

for (const size of SCREENS) {
  test(`every console screen and state fits a ${size.width}px screen`, async ({ browser, baseURL }) => {
    test.setTimeout(240_000)
    const open = (of: typeof size) => visit(browser, baseURL!, of, owner)
    expect(await walk(open, consoleStates(), size)).toEqual([])
  })
}

/** A day so many after another, as the calendar writes them. */
function nextDays(date: string, n: number): string {
  const d = new Date(`${date}T00:00:00Z`)
  d.setUTCDate(d.getUTCDate() + n)
  return d.toISOString().slice(0, 10)
}

/**
 * The console's header stays at the top while the page scrolls under it, so
 * nothing on the page may be drawn over it or take a tap meant for a tab. The
 * calendar's pinned column of room names is the one other thing on the console
 * that is lifted off the page.
 */
test('nothing scrolls over the console’s header', async ({ browser, baseURL }) => {
  const found: string[] = []
  for (const size of SCREENS) {
    const page = await visit(browser, baseURL!, { width: size.width, height: 568 }, owner)
    for (const path of ['/admin/calendar', '/admin/pages']) {
      await page.goto(path)
      await settle(page)
      const over = await page.evaluate(async () => {
        const header = document.querySelector('header.sticky')!
        const most = document.documentElement.scrollHeight - window.innerHeight
        for (let y = 0; y <= most; y += 24) {
          window.scrollTo(0, y)
          await new Promise(requestAnimationFrame)
          const box = header.getBoundingClientRect()
          for (let x = 20; x < box.width; x += 40) {
            for (const down of [box.top + 12, box.top + box.height / 2, box.bottom - 12]) {
              const hit = document.elementFromPoint(x, down)
              if (hit && !header.contains(hit)) return `“${hit.textContent?.trim().slice(0, 30)}” at ${y}px down`
            }
          }
        }
        return null
      })
      if (over) found.push(`${size.width}px ${path}: ${over}`)
    }
    await page.context().close()
  }
  expect(found).toEqual([])
})
