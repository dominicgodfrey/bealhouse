import { Link } from 'react-router'

import type { Room, Stay } from '../lib/api'
import { formatCents } from '../lib/money'
import { staySearch } from '../lib/stay'
import { Photo } from './Photo'
import { buttonPrimary, joinList, quietLink } from './ui'

/**
 * One result.
 *
 * Everything here comes from the API, including the photo fallback: rooms have
 * no uploaded photos until the owner adds them in admin, and a placeholder that
 * lives in the database is one somebody has to remember to delete.
 */
export function RoomCard({ room, stay }: { room: Room; stay: Stay }) {
  const photo = room.photos[0]
  const query = staySearch(stay)

  return (
    <article className="flex flex-col gap-4 rounded-lg border border-sienna-line bg-sienna p-4 sm:flex-row">
      <Photo
        src={photo?.url ?? room.placeholderPhotoUrl}
        alt={photo?.alt ?? ''}
        sources={photo}
        // Full width on a phone, a fixed 224px thumbnail once the card goes
        // side by side.
        sizes="(min-width: 640px) 224px, 100vw"
        className="h-40 w-full rounded object-cover sm:w-56"
      />

      <div className="flex flex-1 flex-col gap-2">
        {/*
          Name and price side by side from lg, where the card has the width.
          Below that they stack: on a phone, side by side, the view was
          squeezed into a column two words wide and the tax note broke over
          three lines with "(8.5%)" alone on the last.
        */}
        <div className="flex flex-col gap-2 lg:flex-row lg:items-start lg:justify-between lg:gap-4">
          <div>
            <h2 className="text-lg font-medium">
              <Link to={`/rooms/${room.slug}?${query}`} className="hover:underline">
                {room.name}
              </Link>
            </h2>
            {room.view && <p className="text-sm text-neutral-500">{room.view}</p>}
          </div>

          {/* The exact total, cents and all, on every card: "$651" under
              "$813.75" read as two kinds of figure in one list. */}
          <div className="tabular-nums lg:text-right">
            <p className="text-lg font-medium">{formatCents(room.quote.totalCents)}</p>
            <p className="text-xs text-neutral-500">
              total incl. {formatCents(room.quote.taxCents)} NH Meals &amp; Rooms tax (
              {room.quote.taxRatePercent}%)
            </p>
          </div>
        </div>

        <p className="text-sm text-neutral-600">
          Sleeps {room.maxOccupancy}&nbsp;· {describeBeds(room)}
        </p>

        {room.amenities.length > 0 && (
          <p className="text-sm text-neutral-600">{joinList(room.amenities)}</p>
        )}

        <div className="mt-auto flex items-center gap-3 pt-2">
          <Link
            to={`/book/${room.slug}?${query}`}
            className={buttonPrimary}
          >
            Book this room
          </Link>
          <Link
            to={`/rooms/${room.slug}?${query}`}
            className={quietLink}
          >
            See the room
          </Link>
        </div>
      </div>
    </article>
  )
}

export function describeBeds(room: Pick<Room, 'beds'>): string {
  if (room.beds.length === 0) return 'Bed details to come'

  return room.beds
    .map((bed) => {
      const name = bed.type.replace('_', ' ')
      // A daybed is already a bed, and so is a sofa bed. Only the sizes — queen,
      // king, full, twin — need the noun added.
      const noun = name.endsWith('bed') ? '' : ' bed'
      const label = bed.count > 1 ? `${bed.count} ${name}${noun}s` : `${name}${noun}`
      return capitalise(bed.location ? `${label} (${bed.location})` : label)
    })
    .join(', ')
}

/**
 * First letter up.
 *
 * Bed types and bed locations are stored lowercase — 'queen', 'sitting room' —
 * because they are enum-ish values rather than prose. Where they are printed as
 * a standalone phrase they read as a sentence fragment, so "queen bed" beside a
 * label was the one lowercase thing on an otherwise capitalised page.
 */
function capitalise(s: string): string {
  return s.charAt(0).toUpperCase() + s.slice(1)
}
