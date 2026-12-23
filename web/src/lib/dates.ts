// Civil dates, the same as everywhere else in this system: 'YYYY-MM-DD'
// strings, never a Date carrying a local time.
//
// A Date is an instant, and the moment one is used for a check-in the guest's
// browser timezone starts deciding what day it is. Someone in Los Angeles
// opening the picker at 9pm would be offered yesterday. Strings and UTC
// arithmetic keep a night at the inn a night at the inn — matching
// internal/civil on the server.

const DAY_MS = 86_400_000

/** The current date at the inn, regardless of where the browser is. */
export function today(): string {
  // en-CA formats as YYYY-MM-DD, which is the shape we want anyway.
  return new Intl.DateTimeFormat('en-CA', { timeZone: 'America/New_York' }).format(new Date())
}

function utc(iso: string): number {
  const [y, m, d] = iso.split('-').map(Number)
  return Date.UTC(y, m - 1, d)
}

function iso(ms: number): string {
  return new Date(ms).toISOString().slice(0, 10)
}

export function addDays(date: string, days: number): string {
  return iso(utc(date) + days * DAY_MS)
}

/**
 * The same day some months on, held to the end of a shorter month: Nov 30 plus
 * three months is Feb 28 (or 29), not Mar 2. The same rule as civil.AddMonths
 * on the server, so the screen and the server agree on a date like the
 * booking-ahead limit.
 */
export function addMonths(date: string, months: number): string {
  const [y, m, d] = date.split('-').map(Number)
  const lastOfTarget = Number(iso(Date.UTC(y, m - 1 + months + 1, 0)).slice(8))
  return iso(Date.UTC(y, m - 1 + months, Math.min(d, lastOfTarget)))
}

/** Nights in a half-open [checkin, checkout) stay. */
export function nights(checkin: string, checkout: string): number {
  return Math.round((utc(checkout) - utc(checkin)) / DAY_MS)
}

/**
 * The check-out that goes with a new check-in: the one already chosen while it
 * is still after it, and otherwise moved along to keep the length of the stay,
 * which is one night if there was none to keep.
 *
 * `was` is the stay as it stood before the check-in began to change, not the
 * last thing the date box reported. Typing 30 over the day reports the 3rd and
 * then the 30th, and a stay measured from the 3rd is weeks long.
 */
export function followCheckin(was: { checkin: string; checkout: string }, checkin: string): string {
  if (!isValidDate(was.checkout)) return addDays(checkin, 1)
  if (was.checkout > checkin) return was.checkout
  const stay = isValidDate(was.checkin) ? nights(was.checkin, was.checkout) : 0
  return addDays(checkin, Math.max(stay, 1))
}

export function isValidDate(date: string): boolean {
  return /^\d{4}-\d{2}-\d{2}$/.test(date) && !Number.isNaN(utc(date))
}

/** The first of the month a date falls in. */
export function startOfMonth(date: string): string {
  return date.slice(0, 7) + '-01'
}

/** Every date in the month, plus the leading blanks that align it to Sunday. */
export function monthGrid(month: string): (string | null)[] {
  const first = startOfMonth(month)
  const start = new Date(utc(first))
  const cells: (string | null)[] = Array<null>(start.getUTCDay()).fill(null)

  for (let d = first; d.slice(0, 7) === first.slice(0, 7); d = addDays(d, 1)) {
    cells.push(d)
  }
  return cells
}

const monthFormat = new Intl.DateTimeFormat('en-US', {
  timeZone: 'UTC',
  month: 'long',
  year: 'numeric',
})

const longFormat = new Intl.DateTimeFormat('en-US', {
  timeZone: 'UTC',
  weekday: 'short',
  month: 'short',
  day: 'numeric',
})

const fullFormat = new Intl.DateTimeFormat('en-US', {
  timeZone: 'UTC',
  weekday: 'short',
  month: 'short',
  day: 'numeric',
  year: 'numeric',
})

const shortFormat = new Intl.DateTimeFormat('en-US', {
  timeZone: 'UTC',
  month: 'short',
  day: 'numeric',
})

/** 'October 2026' */
export function formatMonth(date: string): string {
  return monthFormat.format(new Date(utc(date)))
}

/** 'Thu, Oct 1' */
export function formatLong(date: string): string {
  return longFormat.format(new Date(utc(date)))
}

/** 'Thu, Oct 1, 2026', for a date that may not be this year. */
export function formatFull(date: string): string {
  return fullFormat.format(new Date(utc(date)))
}

/** 'Oct 1' */
export function formatShort(date: string): string {
  return shortFormat.format(new Date(utc(date)))
}

const dateFormat = new Intl.DateTimeFormat('en-US', {
  timeZone: 'UTC',
  month: 'short',
  day: 'numeric',
  year: 'numeric',
})

/** 'Oct 1, 2026' */
export function formatDate(date: string): string {
  return dateFormat.format(new Date(utc(date)))
}

/**
 * 'Thu, Oct 1' this year and 'Thu, Oct 1, 2027' in any other — the console's
 * one way of naming a day. Its lists run well past New Year, and "Aug 23" under
 * "Dec 18" reads as the summer just gone.
 */
export function formatDay(date: string): string {
  return date.slice(0, 4) === today().slice(0, 4) ? formatLong(date) : formatFull(date)
}

/**
 * 'Thu, Oct 1 → Sat, Oct 3', the way the guest's own pages write a stay, with
 * the year once at the end when it is not this one and on both ends when the
 * stay crosses New Year.
 */
export function formatStay(checkin: string, checkout: string): string {
  if (checkin.slice(0, 4) !== checkout.slice(0, 4)) {
    return `${formatFull(checkin)} → ${formatFull(checkout)}`
  }
  return `${formatLong(checkin)} → ${formatDay(checkout)}`
}

/**
 * 'Aug 14 – Oct 31, 2027': an inclusive run of nights, such as a season, always
 * with its year, since a season is only ever about one particular year.
 */
export function formatSpan(first: string, last: string): string {
  if (first.slice(0, 4) !== last.slice(0, 4)) {
    return `${formatDate(first)} – ${formatDate(last)}`
  }
  return `${formatShort(first)} – ${formatDate(last)}`
}

export function dayOfMonth(date: string): number {
  return Number(date.slice(8, 10))
}

const innClock = new Intl.DateTimeFormat('en-US', {
  timeZone: 'America/New_York',
  hour: 'numeric',
  minute: '2-digit',
})

/**
 * '3:45 PM', the clock at the inn, for an instant from the server.
 *
 * The one place this file deals in instants rather than civil dates: a hold
 * runs out at a moment, not on a day. Said in the inn's time because that is
 * the time the inn keeps, with "Eastern" added only for a browser whose own
 * clock reads differently, so a guest in Vermont is not told the obvious and a
 * guest in California is not left to work it out.
 */
export function formatInnTime(iso: string): string {
  const at = new Date(iso)
  const there = innClock.format(at)
  const here = new Intl.DateTimeFormat('en-US', { hour: 'numeric', minute: '2-digit' }).format(at)
  return here === there ? there : `${there} Eastern`
}
