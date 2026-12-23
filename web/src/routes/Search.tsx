import { useEffect, useState } from 'react'
import { useLocation, useSearchParams } from 'react-router'

import { ErrorNote, Layout, Loading } from '../components/Layout'
import { inlineLink } from '../components/ui'
import { RoomCard } from '../components/RoomCard'
import { SearchForm } from '../components/SearchForm'
import { searchRooms } from '../lib/api'
import { inn } from '../lib/contact'
import { formatLong } from '../lib/dates'
import { parseStay } from '../lib/stay'
import { useAsync } from '../lib/useAsync'

export function Search() {
  const [params] = useSearchParams()
  const stay = parseStay(params)
  // Said aloud when the results arrive. The region is always in the page,
  // because a live region that appears with its words already in it is often
  // not read at all.
  const [announcement, setAnnouncement] = useState('')

  return (
    <Layout title="Available rooms">
      <div className="flex flex-col gap-8">
        {/* The results bring their own heading; until there are some, the page
            still has one. */}
        {!stay && <h1 className="sr-only">Find a room</h1>}
        <SearchForm initial={stay ?? undefined} />
        {stay ? (
          <Results stay={stay} onAnnounce={setAnnouncement} />
        ) : (
          <p className="text-neutral-600">Choose your dates to see what is available.</p>
        )}
        <p role="status" className="sr-only">
          {announcement}
        </p>
      </div>
    </Layout>
  )
}

function Results({
  stay,
  onAnnounce,
}: {
  stay: NonNullable<ReturnType<typeof parseStay>>
  onAnnounce: (text: string) => void
}) {
  // The key as well as the stay: it is new with each press of Search, so
  // pressing it again for the same dates asks again. Without it a guest whose
  // search failed, and who was told to try again, pressed Search and nothing
  // happened, however many times.
  const { key } = useLocation()
  const search = useAsync(() => searchRooms(stay), [
    stay.checkin,
    stay.checkout,
    stay.guests,
    key,
  ])

  const found = search.data?.rooms.length
  useEffect(() => {
    if (found === undefined) return
    onAnnounce(
      found === 0
        ? 'Nothing available for those dates.'
        : `${found} ${found === 1 ? 'room' : 'rooms'} available.`,
    )
  }, [found, search.data, onAnnounce])

  if (search.loading) return <Loading what="rooms" page />
  if (search.error) return <ErrorNote error={search.error} onAgain={search.reload} />
  if (!search.data) return null

  const { rooms, nights, accessibilityNotice } = search.data

  return (
    <section className="flex flex-col gap-4">
      <div className="flex flex-col gap-1">
        <h1 className="text-2xl font-semibold tracking-tight">
          {rooms.length === 0
            ? 'Nothing available for those dates'
            : `${rooms.length} ${rooms.length === 1 ? 'room' : 'rooms'} available`}
        </h1>
        <p className="text-sm text-neutral-600">
          {formatLong(stay.checkin)} → {formatLong(stay.checkout)}&nbsp;· {nights}{' '}
          {nights === 1 ? 'night' : 'nights'}&nbsp;· {stay.guests}{' '}
          {stay.guests === 1 ? 'guest' : 'guests'}
        </p>
      </div>

      {/* Where to look next, and what to do about a party no one room takes.
          "Fewer guests" told a family of four to leave somebody at home; the
          way the inn takes them is two rooms, booked one after the other
          (WALK-10). */}
      {rooms.length === 0 && (
        <p className="text-neutral-600">
          Try other dates: the calendar under the dates above greys out the nights with nothing
          free for{' '}
          {stay.guests} {stay.guests === 1 ? 'guest' : 'guests'}.
          {stay.guests > 2 && ' A larger party can also book two rooms, one after the other.'}{' '}
          Or call us on{' '}
          <a href={inn.phoneHref} className={inlineLink}>
            {inn.phone}
          </a>{' '}
          and we will see what we can do.
        </p>
      )}

      {rooms.map((room) => (
        <RoomCard key={room.slug} room={room} stay={stay} />
      ))}

      {/* Shown with every search, not tucked into a room page: a guest with
          mobility needs should learn this here rather than on arrival. */}
      {accessibilityNotice && (
        <p className="rounded-lg border border-sienna-line bg-sienna px-4 py-3 text-sm text-neutral-600">
          {accessibilityNotice}
        </p>
      )}
    </section>
  )
}
