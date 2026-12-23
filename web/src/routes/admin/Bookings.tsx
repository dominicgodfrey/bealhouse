import { useEffect, useRef, useState, type ReactNode } from 'react'
import { Link, useSearchParams } from 'react-router'

import { fetchGuests, fetchStays, type GuestCard } from '../../lib/console'
import { formatDay, today } from '../../lib/dates'
import { ErrorNote, Loading } from '../../components/Layout'
import { useConsoleAsync } from './Console'
import {
  Button,
  ButtonLink,
  Card,
  Empty,
  Field,
  Input,
  Money,
  Screen,
  Section,
  Select,
  StayCard,
  statusWords,
} from './ui'

/**
 * Reservations and the people who made them, behind one search box.
 *
 * They were two screens, and the split was a lie about how an owner looks
 * something up: "Sarah rang" is answered by a name, and whether that lands on a
 * stay or on a person depends on what you happen to want next, not on which tab
 * you opened first. One box, both answers.
 *
 * People appear only once something is typed. With nothing in the box the
 * question is "what is coming up", which is a list of stays — the guest list
 * unfiltered is everybody who has ever booked, and that is a directory rather
 * than an answer.
 *
 * Every filter is in the URL rather than in component state, so the flagged link
 * on the Today screen can land here already narrowed, and so a filtered list is
 * something the owner can leave open, reload, or send to the other phone.
 */
export function Bookings() {
  const [params, setParams] = useSearchParams()

  const filter = {
    from: params.get('from') ?? '',
    to: params.get('to') ?? '',
    status: params.get('status') ?? '',
    q: params.get('q') ?? '',
    flagged: params.get('flagged') === 'true',
  }

  function set(key: string, value: string) {
    const next = new URLSearchParams(params)
    if (value) next.set(key, value)
    else next.delete(key)
    setParams(next, { replace: true })
  }

  // How much of the list to ask for, and which list that was. The bottom of it
  // coming into view asks for more, so a long history is never cut off with
  // nothing said; a different filter starts again from the first page.
  const asked = useRef({ list: '', limit: PAGE })
  const list = JSON.stringify(filter)

  const stays = useConsoleAsync(
    async () => {
      if (asked.current.list !== list) asked.current = { list, limit: PAGE }
      const { limit } = asked.current
      const rows = await fetchStays({
        from: filter.from || undefined,
        to: filter.to || undefined,
        status: filter.status || undefined,
        q: filter.q || undefined,
        flagged: filter.flagged,
        limit,
      })
      return { rows, more: rows.length === limit }
    },
    [filter.from, filter.to, filter.status, filter.q, filter.flagged],
    // The search runs as somebody types, and the list it is narrowing is the
    // thing to read until the narrower one arrives.
    { keep: true },
  )

  // Only when there is something to match. Two requests rather than one
  // combined endpoint, because both read models already exist and answer this
  // exact question — a third query joining them would be a second definition of
  // "matches", and the two would drift.
  const guests = useConsoleAsync(
    () => (filter.q ? fetchGuests({ q: filter.q }) : Promise.resolve([])),
    [filter.q],
    { keep: true },
  )

  const rows = stays.data?.rows
  const cards = rows?.map((stay) => <StayCard key={stay.code} stay={stay} status />)

  function more() {
    if (!rows) return
    asked.current = { list, limit: rows.length + PAGE }
    // The same question asked again for more, so what is on screen stays.
    stays.reload()
  }

  const searching = filter.q !== ''
  const nothingAnywhere = searching && rows?.length === 0 && guests.data?.length === 0

  return (
    <Screen
      // Named as the tab is, so the owner knows which screen they landed on.
      title="Bookings"
      subtitle="Each booking shows what has been paid so far. A card that was refused shows in red."
      actions={
        <ButtonLink to="/admin/bookings/new" kind="primary">
          Take a booking
        </ButtonLink>
      }
    >
      <Search filter={filter} set={set} />

      {filter.flagged && (
        <p className="rounded-lg border border-red-300 bg-red-50 px-4 py-3 text-sm text-red-900">
          Showing only bookings whose balance charge was refused.{' '}
          <button type="button" onClick={() => set('flagged', '')} className="underline">
            Show everything
          </button>
        </p>
      )}

      {/*
        People first when searching. Somebody looking up a name usually wants
        the person — their history, and whatever the owners wrote down — and the
        stays underneath are the same answer at a different altitude.
      */}
      {searching && (guests.data?.length ?? 0) > 0 && (
        <Section title="People">
          {guests.data?.map((guest) => <GuestRow key={guest.id} guest={guest} />)}
        </Section>
      )}
      {guests.error && <ErrorNote error={guests.error} onAgain={guests.reload} />}

      {stays.loading && !rows && <Loading what="bookings" />}
      {stays.error && !rows && <ErrorNote error={stays.error} onAgain={stays.reload} />}

      {searching && (rows?.length ?? 0) > 0 ? (
        <Section title="Bookings">{cards}</Section>
      ) : (
        !searching && cards
      )}

      {stays.data?.more && (
        <WhenSeen key={rows?.length} act={more}>
          {/* Down here, beside what it stopped, and not above the whole list. */}
          {stays.error ? <ErrorNote error={stays.error} onAgain={stays.reload} /> : <Loading what="bookings" />}
        </WhenSeen>
      )}

      {nothingAnywhere && <Empty>Nothing matches that: no bookings and nobody.</Empty>}
      {!searching && rows?.length === 0 && <Empty>No bookings match that.</Empty>}
    </Screen>
  )
}

/** How many bookings the list asks for at a time. */
const PAGE = 200

/**
 * Does something as its place on the page is scrolled near, and again each time
 * it comes back into view.
 */
function WhenSeen({ act, children }: { act: () => void; children: ReactNode }) {
  const place = useRef<HTMLDivElement>(null)
  const latest = useRef(act)
  useEffect(() => {
    latest.current = act
  })

  useEffect(() => {
    const watcher = new IntersectionObserver(
      (seen) => seen.some((entry) => entry.isIntersecting) && latest.current(),
      { rootMargin: '800px' },
    )
    if (place.current) watcher.observe(place.current)
    return () => watcher.disconnect()
  }, [])

  return <div ref={place}>{children}</div>
}

/**
 * One person, as the search returns them. The same card the guest list used to
 * show, so the row an owner learned to read has not changed shape — only where
 * it is found.
 */
function GuestRow({ guest }: { guest: GuestCard }) {
  return (
    <Card>
      <div className="flex flex-wrap items-baseline justify-between gap-2">
        <Link
          to={`/admin/guests/${guest.id}`}
          className="min-w-0 font-medium underline-offset-2 hover:underline"
        >
          {guest.name}
        </Link>
        <span className="text-sm text-neutral-600">
          {guest.stays === 0
            ? 'no stays yet'
            : `${guest.stays} ${guest.stays === 1 ? 'stay' : 'stays'}`}
        </span>
      </div>

      <p className="text-sm text-neutral-600">
        {guest.email}
        {guest.phone && ` · ${guest.phone}`}
      </p>

      <p className="text-sm text-neutral-600">
        <Money cents={guest.lifetimeCents} /> collected
        {guest.lastCheckout && ` · last here ${formatDay(guest.lastCheckout)}`}
        {guest.notes > 0 && ` · ${guest.notes} ${guest.notes === 1 ? 'note' : 'notes'}`}
      </p>
    </Card>
  )
}

/** How long the typing has to stop for before it is searched. */
const PAUSE_MS = 250

/**
 * The box itself, which searches once the typing pauses rather than at every
 * key. Each search is two requests, and an email address typed straight through
 * spent the console's whole allowance for the minute: near its end the results
 * were replaced by "too many requests".
 */
function SearchBox({ value, onSearch }: { value: string; onSearch: (q: string) => void }) {
  const [text, setText] = useState(value)

  // The last search asked for from here. A value that is not it came from the
  // address, by a link or the back button, and belongs in the box.
  const asked = useRef(value)
  useEffect(() => {
    if (value === asked.current) return
    asked.current = value
    setText(value)
  }, [value])

  // As it is when the pause ends: another filter may have changed meanwhile,
  // and searching writes them all to the address together.
  const search = useRef(onSearch)
  useEffect(() => {
    search.current = onSearch
  })

  useEffect(() => {
    if (text === asked.current) return
    const pause = setTimeout(() => {
      asked.current = text
      search.current(text)
    }, PAUSE_MS)
    return () => clearTimeout(pause)
  }, [text])

  return (
    <Input
      value={text}
      onChange={(e) => setText(e.target.value)}
      placeholder="K3F9QX, or Sarah, or sarah@…"
    />
  )
}

function Search({
  filter,
  set,
}: {
  filter: { from: string; to: string; status: string; q: string }
  set: (key: string, value: string) => void
}) {
  const [open, setOpen] = useState(false)

  return (
    <div className="flex flex-col gap-3 rounded-lg border border-neutral-200 bg-white p-4">
      <Field
        label="Find a booking or a guest"
        hint="A booking code, a name, an email address or a phone number."
      >
        <SearchBox value={filter.q} onSearch={(q) => set('q', q)} />
      </Field>

      <button
        type="button"
        onClick={() => setOpen(!open)}
        className="self-start text-sm text-neutral-600 underline"
      >
        {open ? 'Fewer filters' : 'Dates and status'}
      </button>

      {open && (
        <div className="grid gap-3 sm:grid-cols-3">
          <Field label="From" hint="Shows stays that fall on any of these days.">
            <Input type="date" value={filter.from} onChange={(e) => set('from', e.target.value)} />
          </Field>
          <Field label="To">
            <Input type="date" value={filter.to} onChange={(e) => set('to', e.target.value)} />
          </Field>
          <Field label="Status">
            <Select value={filter.status} onChange={(e) => set('status', e.target.value)}>
              <option value="">Any</option>
              {/* The same words as the badge on each booking. */}
              {Object.entries(statusWords).map(([value, words]) => (
                <option key={value} value={value}>
                  {words}
                </option>
              ))}
            </Select>
          </Field>

          <div className="sm:col-span-3">
            <Button onClick={() => set('from', today())}>From today</Button>
          </div>
        </div>
      )}
    </div>
  )
}
