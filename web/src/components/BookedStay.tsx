import type { Booking } from '../lib/api'
import { formatLong } from '../lib/dates'

/**
 * The room, the dates and the party, at the head of a booking's panel. The
 * hold page and the manage page each wrote these lines out, word for word;
 * this is the one copy, so the two pages cannot drift apart.
 */
export function BookedStay({ booking }: { booking: Booking }) {
  return (
    <div>
      <h2 className="font-medium">{booking.rooms[0]?.name}</h2>
      <p className="text-sm text-neutral-600">
        {formatLong(booking.checkin)} → {formatLong(booking.checkout)}&nbsp;· {booking.nights}{' '}
        {booking.nights === 1 ? 'night' : 'nights'}
      </p>
      <p className="text-sm text-neutral-600">
        {booking.guests} {booking.guests === 1 ? 'guest' : 'guests'}
      </p>
    </div>
  )
}
