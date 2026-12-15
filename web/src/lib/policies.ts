import type { PolicyTerms } from './site'
import { inn } from './contact'

/**
 * The policies page's sections, each an editable page slot in the console
 * (Pages). A slot with nothing written shows the wording below.
 *
 * Format of a body: a blank line between rules; the first line of a rule is its
 * label when the rule has more than one line. The figures are `{tokens}`, filled
 * from /api/policies when the page renders, so a section the owner edits still
 * states what the booking engine actually does with money and dates. A token
 * that is not in `tokenNames` is shown as typed, so a typo is visible.
 *
 * The slugs must match console.PageSlugs() on the server.
 */
export const policySections: { slug: string; id?: string; title: string; body: string }[] = [
  {
    slug: 'policies-booking',
    title: 'Booking a room',
    body: `Length of stay
The shortest stay is {shortestStay}. Some dates carry a longer minimum, and the date picker greys out anything it cannot sell you. The longest stay you can book here is {longestStay}, and arrivals can be booked up to {bookAheadMonths} months ahead. For anything longer or later, please contact the inn and we will do our best to accommodate your needs.

Arriving and leaving
Check-in from {checkIn}, check-out by {checkOut}.

Holding a room
Choosing a room holds it for {holdMinutes} minutes while you pay. If the payment is not completed in that time the room goes back on sale.

Tax
New Hampshire Meals & Rooms tax of {taxRate} is added to the room rate. There are no other fees, and every price you are shown before paying already includes the tax.`,
  },
  {
    slug: 'policies-paying',
    title: 'Paying',
    body: `Deposit
A deposit of {deposit} of the total is taken when you book. The balance is charged automatically to the same credit card at 12pm Eastern time, {balanceDays} before you arrive.

Arriving soon
If you book within {shortNoticeDays} of arrival there is no time for that schedule, so the stay is charged in full at the time of booking.`,
  },
  {
    slug: 'policies-cancelling',
    title: 'Changing your mind',
    body: `Cancelling
Cancel more than {freeCancellationDays} before you arrive and you are refunded in full, less the card processing cost below. Cancel inside {freeCancellationDays} and the deposit is kept; anything paid above it is returned.

Processing cost
Our card processor keeps its fee of {processingFee} on a payment even when it is refunded, so that much is retained on any refund. It is not a charge we receive.

Once your stay has started
A stay that has already begun cannot be cancelled here. Please speak to us.

If we cannot honour a booking
In the rare case we cannot give you the room you booked, you are refunded in full, including the processing cost.`,
  },
  {
    slug: 'policies-privacy',
    // The forms and the confirm page link to /policies#privacy.
    id: 'privacy',
    title: 'Your details',
    body: `What we keep
Your name, email address and telephone number, with the dates, room, price and tax rate of each booking; what you send through the contact and events forms; and any short note we make about your stay so a returning guest is remembered. Card details go straight to Stripe, our card processor, and never reach us; we keep only Stripe's reference and the amount. Where a balance is due later, Stripe holds the card, not us.

Who sees it
The people who run the inn; Stripe, for payments; and our email provider, for the messages we send you about a booking. We do not sell or share your details, we send no newsletter, and this site sets no cookies and runs no trackers for visitors. Stripe's own payment form may set its cookies on the payment page.

How long
Booking and payment records for as long as tax and accounting law requires. Messages and notes until they are no longer useful. Server logs are overwritten as they fill, and backups are discarded after two weeks.

The link in your confirmation
It shows your booking and can cancel it, and anyone holding it can do both until it expires, so do not forward the email.

Seeing, correcting or deleting your details
Email {email} or call {phone}. Once we have checked the request is yours, we will tell you what we hold, correct it, or delete it (your name, contact details, messages and notes), keeping only the amounts and dates of payments the law requires us to keep, with your details removed.`,
  },
]

export const policySlugs = new Set(policySections.map((s) => s.slug))

/** The tokens a policies section may use, for the console's hint. */
export const tokenNames = [
  'shortestStay',
  'longestStay',
  'bookAheadMonths',
  'checkIn',
  'checkOut',
  'holdMinutes',
  'taxRate',
  'deposit',
  'balanceDays',
  'shortNoticeDays',
  'freeCancellationDays',
  'processingFee',
  'email',
  'phone',
] as const

export function tokenValues(terms: PolicyTerms): Record<string, string> {
  return {
    shortestStay: nights(terms.minStayNights),
    longestStay: nights(terms.maxStayNights),
    bookAheadMonths: String(terms.maxAdvanceMonths),
    checkIn: clock(terms.checkinTime),
    checkOut: clock(terms.checkoutTime),
    holdMinutes: String(terms.holdMinutes),
    taxRate: `${terms.taxRatePercent}%`,
    deposit: `${terms.depositPercent}%`,
    balanceDays: days(terms.balanceLeadDays),
    shortNoticeDays: days(terms.shortNoticeDays),
    freeCancellationDays: days(terms.freeCancellationLeadDays),
    processingFee: `${terms.refundProcessingPercent}%`,
    email: inn.email,
    phone: inn.phone,
  }
}

export type Rule = { label?: string; text: string }

/** Splits a section body into rules: blank lines between, first line the label. */
export function rules(body: string): Rule[] {
  return body
    .split(/\n\s*\n/)
    .map((p) => p.trim())
    .filter(Boolean)
    .map((p) => {
      const nl = p.indexOf('\n')
      return nl < 0 ? { text: p } : { label: p.slice(0, nl).trim(), text: p.slice(nl + 1).trim() }
    })
}

/** Splits text into literal runs and known `{token}` names, in order. */
export function tokenize(text: string): { token?: string; text: string }[] {
  const known = new Set<string>(tokenNames)
  return text.split(/(\{[a-zA-Z]+\})/).filter(Boolean).map((part) => {
    const name = part.slice(1, -1)
    return part.startsWith('{') && known.has(name) ? { token: name, text: part } : { text: part }
  })
}

export const nights = (n: number) => `${n} ${n === 1 ? 'night' : 'nights'}`
export const days = (n: number) => `${n} ${n === 1 ? 'day' : 'days'}`

/**
 * "15:00" as "3pm", the register the rest of the site writes in, and "15:30"
 * as "3:30pm" with the American colon, as email.Clock writes it in the
 * messages (it was "3.30pm" here, and the two then disagreed off the hour).
 */
export function clock(hhmm: string): string {
  const [h, m] = hhmm.split(':').map(Number)
  if (Number.isNaN(h)) return hhmm

  const suffix = h < 12 ? 'am' : 'pm'
  const hour = h % 12 === 0 ? 12 : h % 12
  return m === 0 ? `${hour}${suffix}` : `${hour}:${String(m).padStart(2, '0')}${suffix}`
}
