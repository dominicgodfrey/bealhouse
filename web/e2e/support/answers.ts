import type { Booking } from '../../src/lib/api'
import type { BookingDetail, RateBoard } from '../../src/lib/console'

/**
 * Whole answers from the inn, for a test that is about what a screen does with
 * one. Given to the page by a route, so nothing is booked, charged or saved.
 *
 * Typed as the app types them, so a field renamed there is a type error here
 * rather than a test of a shape nobody sends.
 */

const quote = {
  nights: 2,
  roomSubtotalCents: 40000,
  taxableCents: 40000,
  taxCents: 3400,
  taxRatePercent: '8.5',
  totalCents: 43400,
  depositCents: 21700,
  balanceCents: 21700,
}

const rooms = [
  {
    slug: 'blue-room',
    name: 'Blue Room',
    checkin: '2027-03-05',
    checkout: '2027-03-07',
    nightlyCents: [20000, 20000],
  },
]

/** The booking's own page: a stay with its deposit paid, unless told otherwise. */
export function booking(over: Partial<Booking> = {}): Booking {
  return {
    code: 'BH-E2EAAA',
    status: 'confirmed',
    checkin: '2027-03-05',
    checkout: '2027-03-07',
    nights: 2,
    guests: 2,
    rooms,
    quote,
    chargeNowCents: 21700,
    balanceChargeOn: '2027-02-26',
    paidCents: 21700,
    outstandingCents: 21700,
    ...over,
  }
}

/** The same stay as the console opens it. */
export function detail(over: Partial<BookingDetail> = {}): BookingDetail {
  return {
    stay: {
      code: 'BH-E2EAAA',
      status: 'confirmed',
      checkin: '2027-03-05',
      checkout: '2027-03-07',
      nights: 2,
      guests: 2,
      rooms: 'Blue Room',
      guestName: 'E2E Caller',
      guestEmail: 'caller@example.test',
      guestPhone: '603 555 0105',
      totalCents: 43400,
      paidCents: 43400,
      outstandingCents: 0,
    },
    rooms,
    quote,
    payments: [
      { kind: 'full', status: 'succeeded', amountCents: 43400, stripeId: 'pi_e2e', at: '2026-12-01T17:00:00Z' },
    ],
    cancellable: false,
    reason: 'The stay has already begun.',
    refundableCents: 43400,
    collectable: false,
    ...over,
  }
}

/** A rate grid of one room and one season, at a price a test can look for. */
export function rateBoard(priceCents: number): RateBoard {
  return {
    seasons: [
      {
        id: 41,
        name: 'E2E Season',
        startsOn: '2027-06-01',
        endsOn: '2027-06-30',
        minStay: null,
        priority: 3,
        prices: { '7': priceCents },
      },
    ],
    rooms: [{ id: 7, slug: 'blue-room', name: 'Blue Room' }],
    defaultMinStay: 2,
    maxStayNights: 31,
    horizon: '2099-12-31',
  }
}
