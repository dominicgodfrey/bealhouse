import { expect, test, type Page } from '@playwright/test'

import { paidStay, type Paid } from './support/booked'
import { SCREENS, walk, type State } from './support/fits'
import { at, told, visitors } from './support/screen'
import { stayFor, staySearch } from './support/window'

/**
 * Every guest page, in every state it gets into, on the screens people hold.
 * phones-console.spec.ts is the same for the console, and says how both work.
 */

// Every fault is in one list already, and none of it depends on timing.
test.describe.configure({ retries: 0 })

const visit = visitors(94)

let booked: Paid

test.beforeAll(async ({ playwright, baseURL }) => {
  booked = await paidStay(playwright, baseURL!, 6, '10.94.250.1')
})

const LONG_ROOM = 'Mrs. Beal’s Grand Two-Bedroom Mountain View Suite'
const LONG_NAME = 'Bartholomew Featherstonehaugh-Cholmondeley'
/** 53 characters with nowhere to break a line. */
const LONG_EMAIL = 'bartholomew.featherstonehaugh@photographystudio.example'
const LONG_ADDRESS = 'https://www.example.org/events/harvest_dinner_with_the_orchestra_2027_at_the_beal_house'
const DEAR = 8_654_321

const photo = '/placeholders/garden-suite.svg'
const roomPhotos = Array.from({ length: 8 }, (_, i) => ({ url: photo, alt: `The room, picture ${i + 1}` }))
const pagePhotos = Array.from({ length: 8 }, (_, i) => ({ path: photo, alt: `The inn, picture ${i + 1}` }))

/** A year in a dear room, at a price that changes with the day of the week. */
function aYear(booking: any) {
  const nightlyCents = Array.from({ length: 365 }, (_, i) => (i % 7 > 4 ? 25_000 : 21_000))
  return {
    ...booking,
    nights: 365,
    rooms: booking.rooms.map((r: any) => ({ ...r, name: LONG_ROOM, nightlyCents })),
    quote: {
      ...booking.quote,
      nights: 365,
      roomSubtotalCents: DEAR,
      taxCents: 735_617,
      totalCents: DEAR + 735_617,
      depositCents: 4_694_969,
      balanceCents: 4_694_969,
    },
    paidCents: 4_694_969,
    outstandingCents: 4_694_969,
  }
}

const soon = () => new Date(Date.now() + 14 * 60_000).toISOString()
const gone = () => new Date(Date.now() - 60_000).toISOString()

/** The booking's public page, told it is somewhere else in its life. */
function booking(change: (b: any) => any) {
  return (page: Page) => told(page, `/api/bookings/${booked.code}`, change)
}

function managed(change: (m: any) => any) {
  return (page: Page) => told(page, `/api/bookings/${booked.code}/manage`, change)
}

const held = (b: any) => ({ ...b, status: 'pending', paidCents: 0, chargeNowCents: DEAR, holdExpiresAt: soon() })

const button = (name: string | RegExp) => (page: Page) => [page.getByRole('button', { name })]
const link = (name: string | RegExp) => (page: Page) => [page.getByRole('link', { name }).first()]

const HOME_CALENDAR = '[class*="top-full"]'

/** The first day that can be chosen in the open calendar. */
const day = (page: Page) => page.locator('button[data-date][aria-disabled="false"]').first()

function guestStates(): State[] {
  const stay = stayFor(14, 2)
  const search = staySearch(stay)
  const room = () => `/rooms/${booked.slug}`
  const book = () => `/book/${booked.slug}?${search}`
  const bookingPage = () => `/bookings/${booked.code}`
  const pay = () => `/bookings/${booked.code}/pay?t=none`
  const manage = () => `/booking/${booked.code}?t=${encodeURIComponent(booked.token)}`
  const intent = `/api/bookings/${booked.code}/payment-intent`

  return [
    { name: 'home', path: () => '/', action: button('Search') },
    {
      name: 'home, dates open',
      path: () => '/',
      over: HOME_CALENDAR,
      then: openDates,
      action: (page) => [day(page)],
      // Seven of them across a phone cannot be 44px; 24 is the least WCAG allows.
      tall: 24,
    },
    {
      name: 'home, choosing the check-out',
      path: () => '/',
      over: HOME_CALENDAR,
      then: async (page) => {
        await openDates(page)
        await day(page).click()
      },
      action: (page) => [day(page), page.getByRole('button', { name: 'Start over' })],
      // A line of text with a 44px tap area hung off it, which the box is not.
      tall: 20,
    },
    {
      name: 'home, dates chosen',
      path: () => '/',
      then: async (page) => {
        await openDates(page)
        await day(page).click()
        await day(page).click()
      },
      action: (page) => [
        page.getByRole('button', { name: 'Search' }),
        page.getByRole('link', { name: /The restaurant/ }),
        page.getByRole('link', { name: /Events/ }).last(),
      ],
    },
    { name: 'search, no dates', path: () => '/search', action: button('Search') },
    {
      name: 'search, dates open',
      path: () => '/search',
      then: openDates,
      action: (page) => [page.getByRole('button', { name: 'Next month' })],
    },
    {
      name: 'search, long names',
      path: () => `/search?${search}`,
      before: (page) =>
        told(page, '/api/availability', (s: any) => ({
          ...s,
          rooms: s.rooms.map((r: any) => ({
            ...r,
            name: LONG_ROOM,
            photos: roomPhotos,
            amenities: [...r.amenities, 'Air conditioning', 'Handmade Hampshire soaps', 'Jacuzzi', 'Coffee and tea in the morning'],
            quote: { ...r.quote, totalCents: DEAR, taxCents: 735_617 },
          })),
        })),
      action: link('Book this room'),
    },
    {
      name: 'search, nothing free',
      path: () => `/search?${search}`,
      before: (page) => told(page, '/api/availability', (s: any) => ({ ...s, rooms: [] })),
      action: button('Search'),
    },
    {
      name: 'rooms, long names',
      path: () => '/rooms',
      before: (page) =>
        told(page, '/api/rooms', (rooms: any[]) =>
          rooms.map((r) => ({ ...r, name: LONG_ROOM, photos: roomPhotos, fromCents: 120_000 })),
        ),
    },
    { name: 'room, no dates', path: room, action: link('Check dates') },
    {
      name: 'room, eight photographs',
      path: () => `${room()}?${search}`,
      before: (page) =>
        told(page, `/api/rooms/${booked.slug}`, (r: any) => ({
          ...r,
          name: LONG_ROOM,
          photos: roomPhotos,
          amenities: Array.from({ length: 13 }, (_, i) => `Handmade Hampshire soap ${i + 1}`),
        })),
      action: link('Book this room'),
    },
    {
      name: 'room, not free',
      path: () => `${room()}?${search}`,
      before: (page) => told(page, `/api/rooms/${booked.slug}`, (r: any) => ({ ...r, available: false })),
      action: link('See what is available'),
      tall: 20,
    },
    {
      name: 'confirm',
      path: book,
      before: (page) => told(page, `/api/rooms/${booked.slug}`, (r: any) => ({ ...r, name: LONG_ROOM })),
      then: fillConfirm,
      action: button('Hold this room'),
    },
    {
      name: 'confirm, a month of nights',
      path: book,
      before: (page) =>
        told(page, `/api/rooms/${booked.slug}`, (r: any) => ({
          ...r,
          nightlyCents: Array.from({ length: 31 }, (_, i) => 20_000 + (i % 3) * 5_000),
          quote: { ...r.quote, nights: 31, roomSubtotalCents: DEAR, taxCents: 735_617, totalCents: DEAR },
        })),
      then: fillConfirm,
      action: button('Hold this room'),
    },
    {
      name: 'confirm, refused',
      path: book,
      before: (page) =>
        page.route(at('/api/bookings'), (route) =>
          route.fulfill({ status: 429, json: { error: 'too many requests; please slow down and try again shortly' } }),
        ),
      then: async (page) => {
        await fillConfirm(page)
        await page.getByRole('button', { name: 'Hold this room' }).click()
        await expect(page.getByRole('alert')).toBeVisible()
      },
      action: button('Hold this room'),
    },
    {
      name: 'confirm, taken',
      path: book,
      before: (page) => told(page, `/api/rooms/${booked.slug}`, (r: any) => ({ ...r, available: false })),
      action: link('See what else is free'),
    },
    { name: 'held', path: bookingPage, before: booking(held), action: link(/^Pay .* and confirm$/) },
    {
      name: 'hold run out',
      path: bookingPage,
      before: booking((b) => ({ ...held(b), holdExpiresAt: gone() })),
      action: link('See what is free for these dates'),
    },
    {
      name: 'paid, still landing',
      path: () => `${bookingPage()}?redirect_status=succeeded`,
      before: booking(held),
      action: link('Back to the inn'),
      tall: 20,
    },
    { name: 'confirmed', path: bookingPage, action: link('Back to the inn'), tall: 20 },
    {
      name: 'expired',
      path: bookingPage,
      before: booking((b) => ({ ...b, status: 'expired', paidCents: 0 })),
      action: link('See what is free for these dates'),
    },
    { name: 'cancelled', path: bookingPage, before: booking((b) => ({ ...b, status: 'cancelled' })) },
    {
      name: 'booking not found',
      path: () => '/bookings/BH-ZZZZZZ',
      action: link('See the rooms'),
    },
    {
      name: 'pay, no card form',
      path: pay,
      before: (page) =>
        page.route(at(intent), (route) =>
          route.fulfill({
            json: { clientSecret: 'pi_e2e_secret_e2e', publishableKey: 'pk_test_e2e', amountCents: DEAR, devPayment: false },
          }),
        ),
      then: (page) => expect(page.getByText(/The card form did not load/)).toBeVisible(),
      action: button('Try again'),
    },
    {
      name: 'pay',
      path: pay,
      before: async (page) => {
        await booking(held)(page)
        await page.route(at(intent), (route) =>
          route.fulfill({ json: { clientSecret: 'x', publishableKey: '', amountCents: DEAR, devPayment: true } }),
        )
      },
      action: button('Pretend the card was accepted'),
    },
    {
      name: 'pay, hold run out',
      path: pay,
      before: async (page) => {
        await booking((b) => ({ ...held(b), holdExpiresAt: gone() }))(page)
        await page.route(at(intent), (route) =>
          route.fulfill({ json: { clientSecret: 'x', publishableKey: '', amountCents: DEAR, devPayment: true } }),
        )
      },
      action: button('Pretend the card was accepted'),
    },
    { name: 'pay, a link that has expired', path: pay, action: link('See your booking'), tall: 20 },
    { name: 'manage', path: manage, action: button('Cancel this booking') },
    {
      name: 'manage, a year at a high price, cancelling',
      path: manage,
      before: managed((m) => ({
        ...m,
        booking: aYear(m.booking),
        refund: { ...m.refund, paidCents: DEAR, alreadyRefundedCents: 100_000, retainedCents: 259_630, refundCents: DEAR - 359_630 },
      })),
      then: (page) => page.getByRole('button', { name: 'Cancel this booking' }).click(),
      action: (page) => [
        page.getByRole('button', { name: /^Yes, cancel and refund/ }),
        page.getByRole('button', { name: 'Keep my booking' }),
      ],
    },
    {
      name: 'manage, card refused',
      path: manage,
      before: managed((m) => ({
        ...m,
        booking: { ...m.booking, balanceRefused: true, balanceChargeOn: undefined, outstandingCents: DEAR },
      })),
      action: button('Cancel this booking'),
    },
    {
      name: 'manage, cancelled before',
      path: manage,
      before: managed((m) => ({
        ...m,
        booking: { ...m.booking, status: 'cancelled' },
        cancellable: false,
        reason: 'This booking has been cancelled.',
        refund: { ...m.refund, paidCents: DEAR, alreadyRefundedCents: DEAR },
      })),
      action: link(/^Download cancellation record/),
      tall: 20,
    },
    {
      name: 'manage, a link that has expired',
      path: () => `/booking/${booked.code}?t=old`,
      action: link('Back to the inn'),
      tall: 20,
    },
    {
      name: 'restaurant, with a menu',
      path: () => '/restaurant',
      before: async (page) => {
        await told(page, '/api/copy/restaurant', (c: any) => ({ ...c, photos: pagePhotos.slice(0, 4) }))
        await told(page, '/api/menu', () => [
          {
            name: 'From the garden, served until the kitchen closes',
            description: 'With bread',
            items: Array.from({ length: 3 }, () => ({
              name: 'Glazed pork with scallions, pickled radish and steamed rice',
              description: 'A long description of what is on the plate, and of where it came from this morning.',
              priceCents: 12_850,
              available: true,
              glutenFree: true,
              vegan: true,
              vegetarian: true,
            })),
          },
        ])
      },
    },
    {
      name: 'restaurant, no menu',
      path: () => '/restaurant',
      before: (page) => told(page, '/api/copy/restaurant', (c: any) => ({ ...c, photos: pagePhotos })),
    },
    {
      name: 'events, with photographs and an address in the words',
      path: () => '/events',
      before: async (page) => {
        await told(page, '/api/copy/events', (c: any) => ({ ...c, photos: pagePhotos }))
        await told(page, '/api/events', () => [
          {
            title: 'Harvest dinner with the Littleton Community Chamber Orchestra',
            happensOn: stay.checkin,
            description: `Tickets: ${LONG_ADDRESS}\nor ${LONG_EMAIL}`,
            photos: pagePhotos.slice(0, 5),
          },
        ])
      },
      action: button('Send it'),
    },
    {
      name: 'local area',
      path: () => '/local-area',
      before: async (page) => {
        await told(page, '/api/copy/local-area', (c: any) => ({
          ...c,
          photos: pagePhotos,
          body: `Trail maps: ${LONG_ADDRESS}`,
        }))
        await told(page, '/api/attractions', () => [
          {
            name: 'Littleton Conservation Commission Riverwalk and Covered Bridge',
            distance: '45 minutes away by car',
            description: 'A sentence or two about it.',
            url: 'https://example.org/',
          },
          { name: 'Chutters', distance: 'Walking distance', description: '', url: '' },
        ])
      },
    },
    {
      name: 'about, eight photographs',
      path: () => '/about',
      before: (page) =>
        told(page, '/api/copy/about', (c: any) => ({ ...c, photos: pagePhotos, body: 'Two people and a house.', written: true })),
      action: button('Send it'),
    },
    {
      name: 'about, sent',
      path: () => '/about',
      before: (page) => page.route(at('/api/inquiries'), (route) => route.fulfill({ status: 201, body: '' })),
      then: async (page) => {
        await page.getByLabel('Your name').fill('E2E Writer')
        await page.getByLabel('Email').fill('writer@example.test')
        await page.getByLabel('Your message').fill('A question.')
        await page.getByRole('button', { name: 'Send it' }).click()
        await expect(page.getByRole('heading', { name: 'Thank you' })).toBeVisible()
      },
    },
    { name: 'policies', path: () => '/policies' },
    { name: 'no such page', path: () => '/no-such-page', action: link('See the rooms') },
  ]
}

/**
 * Opens the calendar on next month, so that a check-in and the check-outs it
 * allows are on the one month a phone shows, whatever day the suite runs on.
 */
async function openDates(page: Page) {
  await page.getByRole('button', { name: /^Dates/ }).click()
  await page.getByRole('button', { name: 'Next month' }).click()
  await expect(day(page)).toBeVisible()
}

async function fillConfirm(page: Page) {
  await page.getByLabel('Name').fill(LONG_NAME)
  await page.getByLabel('Email').fill(LONG_EMAIL)
  await page.getByLabel('Phone').fill('603 555 0100')
  await page.getByRole('checkbox').check()
}

for (const size of SCREENS) {
  test(`every guest page and state fits a ${size.width}px screen`, async ({ browser, baseURL }) => {
    test.setTimeout(240_000)
    expect(await walk((of) => visit(browser, baseURL!, of), guestStates(), size)).toEqual([])
  })
}
