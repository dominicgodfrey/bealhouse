import { Link, useParams, useSearchParams } from 'react-router'

import { ErrorNote, Layout, Loading } from '../components/Layout'
import { describeBeds } from '../components/RoomCard'
import { PriceBreakdown } from '../components/PriceBreakdown'
import { buttonPrimary, quietLink } from '../components/ui'
import { ApiError, fetchRoom, type RoomDetail, type Stay } from '../lib/api'
import { formatLong } from '../lib/dates'
import { parseStay, staySearch } from '../lib/stay'
import { useAsync } from '../lib/useAsync'
import { Gallery, fromRoomPhotos } from '../components/Gallery'
import { NotFoundNote } from './NotFound'

/**
 * The room for the stay in the address, or on its own when that stay is one the
 * inn cannot sell to anybody: a link somebody shared, opened after its dates
 * have passed. The dates are what was refused, and the room is still there to be
 * looked at. Before, the page was the red refusal and nothing else.
 */
async function load(slug: string, stay: Stay | null): Promise<{ room: RoomDetail; refused?: Error }> {
  try {
    return { room: await fetchRoom(slug, stay ?? undefined) }
  } catch (err) {
    if (!stay || !(err instanceof ApiError) || err.status !== 400) throw err
    return { room: await fetchRoom(slug), refused: err }
  }
}

/**
 * One room, with or without dates.
 *
 * Reached from search results it carries the stay through, so the book button
 * needs no re-entry. Reached cold — from a link, or eventually from the
 * marketing site — it describes the room and asks for dates.
 */
export function Room() {
  const { slug = '' } = useParams()
  const [params] = useSearchParams()
  const stay = parseStay(params)

  const answer = useAsync(() => load(slug, stay), [
    slug,
    stay?.checkin,
    stay?.checkout,
    stay?.guests,
  ])
  const room = { ...answer, data: answer.data?.room }

  return (
    <Layout
      title={
        room.error instanceof ApiError && room.error.status === 404
          ? 'Room not found'
          : room.data?.name
      }
    >
      {room.loading && <Loading what="the room" page />}
      {/* The server has already answered this address with a 404; the page
          says the same thing in words and offers the rooms that do exist. */}
      {room.error instanceof ApiError && room.error.status === 404 ? (
        <NotFoundNote
          heading="We could not find that room"
          text="It may have been renamed, or the address may have a typo in it."
        />
      ) : (
        room.error && <ErrorNote error={room.error} onAgain={room.reload} />
      )}

      {room.data && (
        <article className="flex flex-col gap-8">
          {/*
            The header is centred with the rest of the site. What is below it is
            not: the facts are a definition list and the panel beside them is
            how the room gets booked, and both read worse centred.
          */}
          <header className="flex flex-col items-center gap-2 text-center">
            <h1 className="text-3xl font-semibold tracking-tight sm:text-4xl">{room.data.name}</h1>
            {room.data.view && <p className="text-neutral-600">{room.data.view}</p>}
          </header>

          {/*
            One large photograph with the rest as a rail, rather than an even
            grid: the room is what somebody is looking at, and four equal
            quarters make all four small and none of them the subject. The
            room's own photographs are what this page is for, so the first is
            not deferred.
          */}
          <Gallery
            photos={fromRoomPhotos(
              room.data.photos.length > 0
                ? room.data.photos
                : [{ url: room.data.placeholderPhotoUrl, alt: '' }],
            )}
            eager
          />

          {/*
            Two columns from lg, not sm. At 640px a 2fr/1fr split leaves the
            booking panel about 190px wide, which is not enough for a price
            breakdown and a button — the numbers wrapped mid-row and the panel
            was the most cramped thing on the page. Stacked below that, with
            the panel under the description where a thumb reaches it.
          */}
          <div className="grid grid-cols-1 gap-8 lg:grid-cols-[2fr_1fr]">
            <div className="flex flex-col gap-4">
              <p className="max-w-prose text-neutral-700">{room.data.description}</p>

              <dl className="flex flex-col gap-2 text-sm">
                <Fact label="Sleeps" value={String(room.data.maxOccupancy)} />
                <Fact label="Beds" value={describeBeds(room.data)} />
              </dl>

              {/*
                Chips rather than a comma-separated line. A room carries a dozen
                of these — heat, wifi, the toiletries, the jacuzzi where there is
                one — and thirteen things joined by commas is a paragraph
                somebody skims past instead of a list they can scan for the one
                they care about.
              */}
              {room.data.amenities.length > 0 && (
                <div className="flex flex-col gap-2">
                  <h2 className="text-sm text-neutral-500">In this room</h2>
                  <ul className="flex flex-wrap gap-2">
                    {room.data.amenities.map((amenity) => (
                      <li
                        key={amenity}
                        className="rounded-full border border-sienna-line bg-sienna px-3 py-1 text-sm text-neutral-700"
                      >
                        {amenity}
                      </li>
                    ))}
                  </ul>
                </div>
              )}

              <p className="rounded-lg border border-sienna-line bg-sienna px-4 py-3 text-sm text-neutral-600">
                {room.data.accessibilityNotice}
              </p>
            </div>

            {/* self-start: stretched to the height of the description beside it,
                the panel was a tall empty box under one button. */}
            <aside className="flex flex-col gap-3 self-start rounded-lg border border-sienna-line bg-sienna p-4">
              {!room.data.hasDates && (
                <>
                  {answer.data?.refused && <ErrorNote error={answer.data.refused} />}
                  <p className="text-sm text-neutral-600">
                    Choose your dates to see what this room costs.
                  </p>
                  <Link
                    to="/"
                    className={buttonPrimary}
                  >
                    Check dates
                  </Link>
                </>
              )}

              {room.data.hasDates && !room.data.available && (
                <>
                  <p className="text-sm font-medium">Not available</p>
                  {/* The party size is the one reason the page can see for
                      itself, and the one a guest arriving by a shared link
                      for a bigger party would otherwise never guess
                      (SWEEPWEB-17). */}
                  <p className="text-sm text-neutral-600">
                    {stay && stay.guests > room.data.maxOccupancy ? (
                      <>
                        This room sleeps {room.data.maxOccupancy}, and your search is for{' '}
                        {stay.guests} guests.
                      </>
                    ) : (
                      <>
                        This room is taken for {formatLong(room.data.checkin!)} to{' '}
                        {formatLong(room.data.checkout!)}, or the stay is shorter than its
                        minimum.
                      </>
                    )}
                  </p>
                  <Link
                    to={`/search?${staySearch(stay!)}`}
                    className={`self-start ${quietLink}`}
                  >
                    See what is available
                  </Link>
                </>
              )}

              {room.data.hasDates && room.data.available && stay && (
                <>
                  <p className="text-sm text-neutral-600">
                    {formatLong(stay.checkin)} → {formatLong(stay.checkout)}
                  </p>
                  <PriceBreakdown
                    quote={room.data.quote}
                    nightlyCents={room.data.nightlyCents}
                    checkin={stay.checkin}
                  />
                  <Link
                    to={`/book/${room.data.slug}?${staySearch(stay)}`}
                    className={buttonPrimary}
                  >
                    Book this room
                  </Link>
                </>
              )}
            </aside>
          </div>
        </article>
      )}
    </Layout>
  )
}

function Fact({ label, value }: { label: string; value: string }) {
  return (
    <div className="flex gap-2">
      <dt className="w-24 shrink-0 text-neutral-500">{label}</dt>
      <dd>{value}</dd>
    </div>
  )
}
