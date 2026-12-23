import type { Calendar, Span } from './api'
import { addDays, addMonths, nights, startOfMonth } from './dates'

// Turning the API's per-room spans into the two questions the picker asks.
//
// The rule that matters (decision #14): a stay is offerable only if ONE room
// covers all of it. Merging every room's free nights into a single set of
// "available days" would let a guest pick a range that room A covers early and
// room B covers late, with nothing for sale in between — a selection that looks
// fine until the results page comes back empty.
//
// The minimum stay is evaluated at the arrival night only, matching the
// availability query. A three-night season should stop a stay that starts
// inside it, not one that merely passes through.

export type SpanIndex = {
  /** Dates a guest can arrive on: some room can house the whole minimum stay. */
  arrivals: Set<string>
  /** Dates a guest can leave on, given where they are arriving. */
  departures(checkin: string): Set<string>
  /** Whether any room covers this exact stay. */
  covers(checkin: string, checkout: string): boolean
  empty: boolean
  /** The longest stay on sale, so the picker can say why it stops offering. */
  maxStayNights: number
}

/** How many months a guest can browse at least, whatever is on sale in them. */
const MONTHS_TO_BROWSE = 12

/**
 * The last month the picker has to be able to show: the one the longest stay
 * from the last arrival ends in, so that no stay on sale is out of its reach.
 *
 * Twelve months from this one used to be all there was. With guests allowed to
 * book eleven or twelve months ahead, the picker named a last day to arrive on
 * and stopped before it, or before the days a guest could leave on.
 */
export function lastMonthOffered(calendar: Calendar | null, today: string): string {
  const year = addMonths(startOfMonth(today), MONTHS_TO_BROWSE - 1)
  if (!calendar?.lastArrival) return year
  const last = startOfMonth(addDays(calendar.lastArrival, calendar.maxStayNights))
  return last > year ? last : year
}

/** offsetIn returns how far into a span a date falls, or -1 if it is outside. */
function offsetIn(span: Span, date: string): number {
  const offset = nights(span.start, date)
  return offset >= 0 && offset < span.minStays.length ? offset : -1
}

export function indexSpans(calendar: Calendar | null): SpanIndex {
  const spans: Span[] = calendar?.rooms.flatMap((room) => room.spans) ?? []

  // The longest stay on sale (decision #27). Sent by the API rather than
  // hardcoded here, and mirrored by availability.Search on the server, so a
  // guest cannot get a longer stay through by editing the request. Zero or a
  // missing value means no cap, matching how the server reads it.
  const maxStayNights = calendar?.maxStayNights ?? 0

  // ISO dates compare as strings. Missing means no limit, as the server reads it.
  const lastArrival = calendar?.lastArrival

  const arrivals = new Set<string>()
  for (const span of spans) {
    for (let offset = 0; offset < span.minStays.length; offset++) {
      const date = addDays(span.start, offset)
      if (lastArrival && date > lastArrival) break
      // A minimum over the longest stay sells nothing: offered, it was a
      // check-in with no check-out to go with it.
      if (maxStayNights > 0 && span.minStays[offset] > maxStayNights) continue
      // Room to leave again: the nights the minimum demands have to fit inside
      // what is left of this run.
      if (offset + span.minStays[offset] <= span.minStays.length) {
        arrivals.add(date)
      }
    }
  }

  function departures(checkin: string): Set<string> {
    const out = new Set<string>()
    for (const span of spans) {
      const offset = offsetIn(span, checkin)
      if (offset < 0) continue

      let remaining = span.minStays.length - offset
      if (maxStayNights > 0) {
        remaining = Math.min(remaining, maxStayNights)
      }
      for (let stay = span.minStays[offset]; stay <= remaining; stay++) {
        out.add(addDays(checkin, stay))
      }
    }
    return out
  }

  return {
    arrivals,
    departures,
    covers: (checkin, checkout) => departures(checkin).has(checkout),
    empty: spans.length === 0,
    maxStayNights,
  }
}
