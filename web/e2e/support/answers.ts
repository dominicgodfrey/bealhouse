import type { Booking } from '../../src/lib/api'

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
