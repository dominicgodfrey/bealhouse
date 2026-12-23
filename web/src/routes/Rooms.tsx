import { Link } from 'react-router'

import { fetchPageCopy, fetchRoomCards, paragraphs, type RoomCard } from '../lib/site'
import { formatCentsShort } from '../lib/money'
import { useAsync } from '../lib/useAsync'
import { ErrorNote, Layout, Loading, Prose, settled } from '../components/Layout'
import { Photo } from '../components/Photo'

/**
 * The seven rooms, without dates.
 *
 * This is the page somebody arrives at from a search engine before they have
 * decided when to come, so it describes the rooms and lets the visitor pick
 * dates on the room page or through the search. It deliberately does not ask
 * for dates first: a wall of form fields between a stranger and a photograph of
 * the room is how a direct booking becomes an OTA booking.
 */
export function Rooms() {
  const rooms = useAsync(fetchRoomCards, [])
  const copy = useAsync(() => fetchPageCopy('rooms'), [])
  const ready = settled(rooms, copy)

  return (
    <Layout title="Rooms">
      <div className="flex flex-col gap-8">
        <div className="flex flex-col items-center gap-3 text-center">
          <h1 className="text-3xl font-semibold tracking-tight sm:text-4xl">The rooms</h1>
          {ready && copy.data && (
            <Prose heading={copy.data.heading} paragraphs={paragraphs(copy.data.body)} />
          )}
        </div>

        {!ready && <Loading what="the rooms" page />}
        {ready && rooms.error && <ErrorNote error={rooms.error} onAgain={rooms.reload} />}

        {ready && (
          <div className="grid grid-cols-1 gap-6 sm:grid-cols-2">
            {rooms.data?.map((room, i) => <Card key={room.slug} room={room} top={i < 2} first={i === 0} />)}
          </div>
        )}
      </div>
    </Layout>
  )
}

/**
 * `top` is a card in the first row (both on a laptop, the first and the top of
 * the second on a phone), whose photograph is loaded straight away rather than
 * lazily: lazy loading waits for layout, and the first card's photograph is the
 * largest thing this page paints on a phone (A11Y-7). `first` also asks for it
 * ahead of everything else.
 */
function Card({ room, top, first }: { room: RoomCard; top: boolean; first: boolean }) {
  // The owner's own photograph when there is one, and the placeholder drawing
  // when there is not — never a broken image, and never a stock photo of
  // somebody else's inn.
  const photo = room.photos[0]

  return (
    <Link
      to={`/rooms/${room.slug}`}
      className="flex flex-col gap-3 rounded-lg border border-sienna-line bg-sienna p-4 transition hover:border-neutral-400"
    >
      <Photo
        src={photo?.url ?? room.placeholderPhotoUrl}
        alt={photo?.alt ?? ''}
        sources={photo}
        // One column on a phone and two from sm, inside the page's 64rem and
        // the card's own padding: 444px once the page stops widening. It said
        // 320px for a three-column grid this page never had, so a wide screen
        // got the rung below what it showed and a soft photograph (SWEEPWEB-12).
        // The first card's photograph is preloaded from the head at these same
        // sizes (roomCardSizes in internal/httpx/meta.go): change both together.
        sizes="(min-width: 1024px) 444px, (min-width: 640px) calc(50vw - 68px), calc(100vw - 64px)"
        className="aspect-[4/3] w-full rounded object-cover"
        loading={top ? 'eager' : 'lazy'}
        fetchPriority={first ? 'high' : undefined}
      />

      <div className="flex flex-wrap items-baseline justify-between gap-2">
        <h2 className="text-lg font-semibold tracking-tight">{room.name}</h2>
        {/*
          Absent rather than zero when the calendar prices no nights: such a room
          cannot be sold at all, and "from $0" is a promise the booking flow then
          refuses to honour.
        */}
        {room.fromCents !== undefined && (
          <span className="text-sm text-neutral-600">
            from {formatCentsShort(room.fromCents)} a night
          </span>
        )}
      </div>

      <p className="text-sm text-neutral-600">
        Sleeps {room.maxOccupancy}
        {room.view && `\u00a0· ${room.view}`}
      </p>

      {room.description && (
        <p className="line-clamp-3 text-sm text-neutral-700">{room.description}</p>
      )}
    </Link>
  )
}
