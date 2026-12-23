// The shapes the Go API returns.
//
// Hand-written for now. Architecture decision #3 has these generated from an
// OpenAPI spec so the two sides cannot drift; until the annotations exist,
// these live here and are the one place to fix when they do.

import type { PhotoSources } from '../components/Photo'
import { staySearch } from './stay'

export type Quote = {
  nights: number
  roomSubtotalCents: number
  taxableCents: number
  taxCents: number
  /** The rate the tax line was charged at, as written: '8.5'. */
  taxRatePercent: string
  totalCents: number
  depositCents: number
  balanceCents: number
}

export type Bed = { type: string; count: number; location?: string }
export type Photo = { url: string; alt: string } & PhotoSources

export type Room = {
  id: number
  slug: string
  name: string
  description: string
  view?: string
  maxOccupancy: number
  amenities: string[]
  beds: Bed[]
  photos: Photo[]
  placeholderPhotoUrl: string
  nightlyCents: number[]
  quote: Quote
}

export type SearchResult = {
  checkin: string
  checkout: string
  nights: number
  guests: number
  rooms: Room[]
  accessibilityNotice: string
}

export type RoomDetail = Room & {
  isAccessible: boolean
  accessibilityFeatures: string[]
  accessibilityNotice: string
  hasDates: boolean
  available: boolean
  checkin?: string
  checkout?: string
  nights?: number
  guests?: number
  /** What booking now takes at the pay page: the deposit, or all of a short-notice stay. */
  chargeNowCents?: number
  /** When the rest comes off the card; absent when nothing is left for later. */
  balanceChargeOn?: string
}

/** An unbroken run of sellable nights in one room. */
export type Span = { start: string; minStays: number[] }

export type Calendar = {
  from: string
  to: string
  guests: number
  rooms: { slug: string; spans: Span[] }[]
  /** The longest stay on sale. Longer ones are arranged with the inn directly. */
  maxStayNights: number
  /** The latest arrival on sale (settings: how far ahead guests may book). */
  lastArrival?: string
}

export type BookedRoom = {
  slug: string
  name: string
  view?: string
  checkin: string
  checkout: string
  nightlyCents: number[]
}

export type Booking = {
  code: string
  status: 'pending' | 'confirmed' | 'cancelled' | 'expired'
  checkin: string
  checkout: string
  nights: number
  guests: number
  rooms: BookedRoom[]
  quote: Quote
  chargeNowCents: number
  /** Present only while a scheduled charge is really coming. */
  balanceChargeOn?: string
  /** Collected toward the stay so far, never more than the total. */
  paidCents: number
  /** What the stay still owes, worked out on the server (stay.Owed). Displayed, never recomputed here. */
  outstandingCents: number
  /** The card refused the scheduled balance. Only the signed manage link says so. */
  balanceRefused?: boolean
  holdExpiresAt?: string
  guest?: { name: string; email: string; phone?: string }
  /**
   * Opens a payment for this booking, and nothing else. Only on the answer to
   * making the hold, to the browser that made it (lib/payToken.ts).
   */
  payToken?: string
}

/**
 * ApiError carries the message the server wrote.
 *
 * The API answers a failed booking with a sentence a guest can act on — "that
 * room has just been taken" — so throwing away the body and showing "HTTP 409"
 * would be discarding the only useful part.
 */
export class ApiError extends Error {
  status: number

  constructor(status: number, message: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
  }
}

/**
 * What a guest reads when the request never reached the inn at all — a dropped
 * connection, a phone between masts — or its answer never came back whole. The
 * browser's own words for this are "Failed to fetch" in Chrome and "Load
 * failed" in Safari, which say nothing a guest can act on. Nor does a proxy's
 * 502 in the seconds a restart takes, or a hotel network's sign-in page where
 * the answer should be.
 */
const unreachable =
  "We could not reach the inn just now. Check your connection and try again."

/**
 * How far the server's clock is ahead of this device's, in milliseconds.
 *
 * A hold's expiry is an instant on the server's clock, and a countdown against
 * the device's own is only as right as the device. A phone set by hand, or a
 * laptop whose time zone was changed without its clock, can be off by minutes or
 * hours — and a guest whose device runs twenty minutes fast was told their hold
 * had run out the moment it was made, beside a button that would still have
 * paid for it (P3-DATES-2). Every response carries the server's Date header, so
 * the difference is measured on the way past rather than asked for.
 *
 * Left at zero within half a minute: the header is whole seconds and arrives
 * after a network trip, so a correction that small would only make a device
 * that is right a second wrong.
 */
let serverClockOffsetMs = 0

function noteServerClock(response: Response) {
  const header = response.headers.get('Date')
  const server = header ? Date.parse(header) : Number.NaN
  if (Number.isNaN(server)) return
  const offset = server - Date.now()
  serverClockOffsetMs = Math.abs(offset) > 30_000 ? offset : 0
}

/** Now, by the server's clock, for anything counting down to a server instant. */
export function serverNow(): number {
  return Date.now() + serverClockOffsetMs
}

export async function request<T>(path: string, init?: RequestInit): Promise<T> {
  let response: Response
  try {
    response = await fetch(path, {
      ...init,
      // A form names its own type, with the boundary only fetch knows.
      headers:
        init?.body instanceof FormData
          ? init.headers
          : { 'Content-Type': 'application/json', ...init?.headers },
    })
  } catch (err) {
    // A request the caller cancelled is not a network failure.
    if (err instanceof DOMException && err.name === 'AbortError') throw err
    throw new ApiError(0, unreachable)
  }

  noteServerClock(response)

  if (!response.ok) {
    const body = await response.json().catch(() => null)
    const said = typeof body?.error === 'string' ? body.error : ''
    // The inn's own refusals always come with a sentence. Without one it was
    // the proxy answering for a server that is not there.
    if (!said && response.status >= 502) throw new ApiError(response.status, unreachable)
    throw new ApiError(response.status, said || 'Something went wrong. Please try again.')
  }

  // Some answers to a request that did exactly what was asked have no body:
  // signing out and revoking a passkey (204), a refund or a payment link queued
  // (202), and a message received from the contact or events form (201).
  // Parsing an empty body as JSON throws, and only the 204 was let through, so
  // every refund the console sent and every message a guest sent was shown as
  // a failure after it had worked (P7-WEB-7).
  //
  // A 200 always has one. Empty, cut short or not JSON, it is not the inn's
  // answer, and must not be read as "nothing there" or as done.
  try {
    const text = await response.text()
    if (text === '' && response.status !== 200) return undefined as T
    return JSON.parse(text) as T
  } catch (err) {
    if (err instanceof DOMException && err.name === 'AbortError') throw err
    throw new ApiError(0, unreachable)
  }
}

export type Stay = {
  checkin: string
  checkout: string
  guests: number
}

export function searchRooms(stay: Stay): Promise<SearchResult> {
  return request<SearchResult>(`/api/availability?${staySearch(stay)}`)
}

export function fetchRoom(slug: string, stay?: Stay): Promise<RoomDetail> {
  const query = stay ? `?${staySearch(stay)}` : ''
  return request<RoomDetail>(`/api/rooms/${encodeURIComponent(slug)}${query}`)
}

export function fetchCalendar(opts: {
  from: string
  to: string
  guests: number
}): Promise<Calendar> {
  const query = new URLSearchParams({
    from: opts.from,
    to: opts.to,
    guests: String(opts.guests),
  })
  return request<Calendar>(`/api/calendar?${query}`)
}

export function fetchBooking(code: string): Promise<Booking> {
  return request<Booking>(`/api/bookings/${encodeURIComponent(code)}`)
}

export type PaymentIntent = {
  /**
   * Authorises the browser to complete this one payment, and nothing else. It
   * is a credential: it belongs in Stripe's card form and in no log, URL or
   * error message.
   */
  clientSecret: string

  /** Stripe's public account identifier. Safe to hold; useless on its own. */
  publishableKey: string

  /** What the card will be charged, decided by the server from the booking. */
  amountCents: number

  /**
   * The server is running against the fake processor, so there is no card form
   * to mount and the stand-in button applies. Never true on a deploy that can
   * take real money.
   */
  devPayment: boolean
}

/**
 * Opens a payment for a booking.
 *
 * Sends no body on purpose. The amount is the server's to decide from the
 * booking it already has; anything this file could add would be a guest naming
 * their own price.
 *
 * The token is the payment token (lib/payToken.ts). Like the manage link's, it
 * is a capability: it belongs in this request and in no log or analytics call.
 */
export function openPayment(code: string, token: string | null): Promise<PaymentIntent> {
  const query = token ? `?${new URLSearchParams({ t: token })}` : ''
  return request<PaymentIntent>(
    `/api/bookings/${encodeURIComponent(code)}/payment-intent${query}`,
    { method: 'POST' },
  )
}

/**
 * Stands in for the card form against the fake processor.
 *
 * The route exists only when the server has no Stripe configuration at all and
 * is running in dev, so this 404s everywhere it should.
 */
export function devPay(code: string): Promise<{ status: string }> {
  return request<{ status: string }>(`/api/dev/pay/${encodeURIComponent(code)}`, {
    method: 'POST',
  })
}

/** What cancelling a stay today would return (decisions #9 and #26). */
export type RefundPreview = {
  paidCents: number
  /**
   * Refunds sent or queued before this cancellation, such as a goodwill refund
   * from the inn. Paid, less this, less retained, is the refund.
   */
  alreadyRefundedCents: number
  retainedCents: number
  refundCents: number
  /** Inside seven days, where the deposit is forfeit. */
  late: boolean
}

export type ManagedBooking = {
  booking: Booking
  refund: RefundPreview
  cancellable: boolean
  /** Why not, in words for the guest. Empty when it is. */
  reason?: string
}

/**
 * The guest's own view of their booking, behind the signed link.
 *
 * The token comes from the URL and goes straight back to the server. It is a
 * capability: it belongs in this request and in no log or analytics call.
 */
export function fetchManagedBooking(code: string, token: string): Promise<ManagedBooking> {
  const query = new URLSearchParams({ t: token })
  return request<ManagedBooking>(`/api/bookings/${encodeURIComponent(code)}/manage?${query}`)
}

/**
 * Where the confirmation PDF lives.
 *
 * A URL rather than a fetch: it is handed to an <a href> so the browser
 * downloads it the way it downloads anything, filename and all.
 */
export function confirmationPdfUrl(code: string, token: string): string {
  const query = new URLSearchParams({ t: token })
  return `/api/bookings/${encodeURIComponent(code)}/confirmation.pdf?${query}`
}

/**
 * Cancels the stay. `refundCents` is the figure the page showed beside the
 * button, sent so the server can refuse if it has moved since (the clock
 * crossing into the last seven days, a refund sent meanwhile) rather than
 * cancel for a different amount. It is never the amount refunded: the server
 * works that out.
 */
export function cancelBooking(
  code: string,
  token: string,
  refundCents: number,
): Promise<RefundPreview> {
  const query = new URLSearchParams({ t: token })
  return request<RefundPreview>(`/api/bookings/${encodeURIComponent(code)}/cancel?${query}`, {
    method: 'POST',
    body: JSON.stringify({ refundCents }),
  })
}

/**
 * Books a room and holds it. `press` names this press of the button: sent again
 * under the same name, it is answered with the booking it already made
 * (lib/holdRequest.ts). A header rather than a field, because a server that does
 * not know it refuses the field and ignores the header.
 */
export function createBooking(press: string, body: {
  roomSlug: string
  checkin: string
  checkout: string
  guests: number
  expectedTotalCents: number
  guest: { name: string; email: string; phone: string }
  /**
   * The policies tick-box. Required — the server refuses the booking without
   * it, because a disabled button is a suggestion to anything that is not a
   * browser. What gets stored is the server's own timestamp, never a value
   * from here.
   */
  acceptedPolicies: boolean
}): Promise<Booking> {
  return request<Booking>('/api/bookings', {
    method: 'POST',
    headers: { 'Idempotency-Key': press },
    body: JSON.stringify(body),
  })
}
