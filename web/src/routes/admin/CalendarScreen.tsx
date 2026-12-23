import { useEffect, useMemo, useRef, useState } from 'react'
import { Link } from 'react-router'

import {
  blockAllRooms,
  createBlock,
  fetchGrid,
  removeBlock,
  type BlockedAll,
  type CalendarRoom,
  type Occupancy,
} from '../../lib/console'
import {
  addDays,
  addMonths,
  dayOfMonth,
  formatDay,
  formatMonth,
  isValidDate,
  nights,
  startOfMonth,
  today,
} from '../../lib/dates'
import { ErrorNote } from '../../components/Layout'
import { useConsole, useConsoleAsync } from './Console'
import {
  Arriving,
  Aside,
  Button,
  Card,
  Field,
  Fields,
  Input,
  Saved,
  Screen,
  Section,
  Select,
  report,
} from './ui'

/**
 * The seven-row grid, and the place rooms are taken off sale.
 *
 * Bookings, holds and blocks are drawn together because they are stored
 * together — that is the architectural bet — and because "why can I not sell
 * this room" is one question with three possible answers. A hold is drawn
 * differently from a booking on purpose: a room shaded by one is probably about
 * to come back.
 *
 * A month at a time. The grid renders a column per night, and a phone laying out
 * a year of them is a phone that stops responding.
 */
export function CalendarScreen() {
  const [month, setMonth] = useState(startOfMonth(today()))

  const from = month
  const to = addMonths(month, 1)

  const grid = useConsoleAsync(() => fetchGrid(from, to), [from, to])

  // On a phone the grid opens at the 1st and today can be a long swipe away,
  // so this month opens scrolled to today.
  const scroller = useRef<HTMLDivElement>(null)
  const loaded = grid.data !== null
  useEffect(() => {
    const box = scroller.current
    const cell = box?.querySelector<HTMLElement>('[data-today]')
    const names = box?.querySelector<HTMLElement>('th')
    if (box && cell && names) box.scrollLeft = cell.offsetLeft - names.offsetWidth
  }, [loaded, month])

  // The rooms as last read, for the form below. It stays on the screen while
  // another month is on its way, with whatever has been filled in.
  const [rooms, setRooms] = useState<CalendarRoom[] | null>(null)
  useEffect(() => {
    if (grid.data) setRooms(grid.data.rooms)
  }, [grid.data])

  const days = useMemo(() => {
    const out: string[] = []
    for (let d = from; d < to; d = addDays(d, 1)) out.push(d)
    return out
  }, [from, to])

  return (
    <Screen
      title={formatMonth(month)}
      subtitle="Which rooms are taken each night. Tap a booking to open it."
      actions={
        <div className="flex gap-2">
          <Button label="The month before" onClick={() => setMonth(addMonths(month, -1))}>
            ←
          </Button>
          <Button
            onClick={() => setMonth(startOfMonth(today()))}
            disabled={month === startOfMonth(today())}
          >
            This month
          </Button>
          <Button label="The month after" onClick={() => setMonth(addMonths(month, 1))}>
            →
          </Button>
        </div>
      }
    >
      <Arriving what="the calendar" answer={grid} />

      {grid.data && (
        <>
          <Legend />

          {/*
            Scrolls inside itself rather than making the page scroll sideways.
            The room names are the one column that has to stay put, or the owner
            loses track of which row they are reading on a phone.

            isolate, so that the pinned names stay in here: they are lifted off
            the page as the console's header is, and slid over it.

            Focusable and named, so the arrow keys can scroll it: a month with
            nothing booked has no link inside to tab to, and the second half of
            it was then out of reach of a keyboard (A11Y-8).
          */}
          <div
            ref={scroller}
            tabIndex={0}
            role="region"
            aria-label="The month by room"
            className="isolate overflow-x-auto rounded-lg border border-neutral-200 bg-white"
          >
            {/* Fixed narrow nights on a phone, where it scrolls; on a laptop
                the month fits the page, where it used to stop at the 26th. */}
            <table className="border-separate border-spacing-0 text-xs md:w-full">
              <thead>
                <tr>
                  <th className="sticky left-0 z-10 border-b border-neutral-200 bg-white px-3 py-2 text-left font-medium">
                    Room
                  </th>
                  {days.map((day) => (
                    <th
                      key={day}
                      data-today={day === today() || undefined}
                      aria-current={day === today() ? 'date' : undefined}
                      className={`w-7 border-b px-0 py-2 text-center md:w-auto ${
                        day === today()
                          ? 'border-neutral-900 font-semibold text-neutral-900'
                          : 'border-neutral-200 font-normal text-neutral-500'
                      }`}
                    >
                      {dayOfMonth(day)}
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {grid.data.rooms.map((room) => (
                  <Row key={room.id} room={room} days={days} />
                ))}
              </tbody>
            </table>
          </div>
        </>
      )}

      {rooms && (
        <Blocks
          rooms={rooms}
          shown={grid.data?.rooms ?? []}
          onChanged={(from) => {
            // To the month it was about, which is often not the one on screen:
            // there the block shows, or whatever already has the room. Not to
            // a month gone by, which is a year mistyped.
            if (from && isValidDate(from) && from >= startOfMonth(today())) {
              setMonth(startOfMonth(from))
            }
            grid.reload()
          }}
        />
      )}
    </Screen>
  )
}

const tones: Record<string, string> = {
  booking: 'bg-neutral-800',
  hold: 'bg-amber-400',
  block: 'bg-neutral-400',
}

function Legend() {
  return (
    <div className="flex flex-wrap gap-4 text-xs text-neutral-600">
      {[
        ['booking', 'Booked'],
        ['hold', 'Held while a guest pays'],
        ['block', 'Blocked by you'],
      ].map(([kind, label]) => (
        <span key={kind} className="flex items-center gap-1.5">
          <span className={`h-3 w-3 rounded-sm ${tones[kind]}`} />
          {label}
        </span>
      ))}
    </div>
  )
}

function Row({ room, days }: { room: CalendarRoom; days: string[] }) {
  // The span covering each night, resolved once per row rather than searched
  // per cell. Half-open: a night is covered when it is on or after startsOn and
  // strictly before endsOn, which is what makes a same-day turnover show one
  // room changing hands rather than two rooms overlapping.
  const cover = new Map<string, Occupancy>()
  for (const span of room.occupancy) {
    for (let d = span.startsOn; d < span.endsOn; d = addDays(d, 1)) cover.set(d, span)
  }

  return (
    <tr>
      <th className="sticky left-0 z-10 border-b border-neutral-100 bg-white px-3 py-2 text-left font-normal whitespace-nowrap">
        {room.name}
      </th>
      {days.map((day) => {
        const span = cover.get(day)
        return (
          <td key={day} className="border-b border-neutral-100 p-0">
            {span ? (
              <Cell span={span} />
            ) : (
              <div className="h-8 w-7 border-l border-neutral-100 md:w-full" />
            )}
          </td>
        )
      })}
    </tr>
  )
}

function Cell({ span }: { span: Occupancy }) {
  const label =
    span.kind === 'block'
      ? span.reason || 'Blocked'
      : `${span.guestName || 'Booking'} · ${span.bookingCode ?? ''}`

  const box = <div
      className={`h-8 w-7 border-l border-white/40 md:w-full ${tones[span.kind]}`}
      title={label}
    />

  return span.bookingCode ? (
    <Link to={`/admin/bookings/${span.bookingCode}`}>{box}</Link>
  ) : (
    box
  )
}

/** The room choice that blocks every room at once. No room has this id. */
const ALL_ROOMS = -1

/**
 * Taking a room off sale, and putting it back.
 *
 * The dates are half-open like every other span here — "back on sale" is the
 * morning it frees up, not the last night blocked — and the form says so rather
 * than leaving the owner to discover it by blocking one night too few.
 */
function Blocks({
  rooms,
  shown,
  onChanged,
}: {
  /** The rooms to choose from. */
  rooms: CalendarRoom[]
  /** The rooms with what they hold in the month on screen, once that is known. */
  shown: CalendarRoom[]
  /** Something may have changed; `from` is the first night it was about. */
  onChanged: (from?: string) => void
}) {
  const { refresh } = useConsole()

  const [form, setForm] = useState({
    roomId: 0,
    from: today(),
    to: addDays(today(), 1),
    reason: '',
  })
  const [working, setWorking] = useState(false)
  const [error, setError] = useState<Error | null>(null)
  const [outcome, setOutcome] = useState<BlockedAll | null>(null)

  const blocks = shown.flatMap((room) =>
    room.occupancy.filter((o) => o.kind === 'block').map((o) => ({ room, block: o })),
  )

  async function add() {
    setWorking(true)
    setError(null)
    setOutcome(null)
    try {
      // Every room is one request and one transaction on the server, which
      // blocks the free rooms, names the rest and what has them, and either
      // all of that commits or none of it does. It used to be a loop of single
      // blocks here, which left half the inn blocked and unseen when a request
      // failed partway, and called any refusal at all "already taken".
      if (form.roomId === ALL_ROOMS) {
        setOutcome(await blockAllRooms(form))
      } else {
        await createBlock(form)
      }
      setForm((f) => ({ ...f, reason: '' }))
    } catch (err) {
      report(err, refresh, setError)
    } finally {
      // Whatever happened, the grid shows what is true now.
      onChanged(form.from)
      setWorking(false)
    }
  }

  // Which block is on its way back on sale. A second tap while the first is
  // in flight would otherwise come back "no such block" for one that was
  // removed (P3-OWNER-8).
  const [dropping, setDropping] = useState<number | null>(null)

  async function drop(id: number) {
    setError(null)
    setDropping(id)
    try {
      await removeBlock(id)
    } catch (err) {
      report(err, refresh, setError)
    } finally {
      // After a failure too: the block may be gone and only the answer lost.
      onChanged()
      setDropping(null)
    }
  }

  const span = nights(form.from, form.to)

  return (
    <>
      <Section title="Block a room">
        <Card>
          {error && <ErrorNote error={error} />}
          {outcome && <BlockAllOutcome outcome={outcome} />}

          <Fields busy={working}>
            <Field label="Room">
              <Select
                value={form.roomId}
                onChange={(e) => {
                  setForm((f) => ({ ...f, roomId: Number(e.target.value) }))
                  setOutcome(null)
                }}
              >
                <option value={0}>Choose a room…</option>
                <option value={ALL_ROOMS}>Every room</option>
                {rooms.map((room) => (
                  <option key={room.id} value={room.id}>
                    {room.name}
                  </option>
                ))}
              </Select>
            </Field>

            <div className="grid gap-3 sm:grid-cols-2">
              <Field label="First night blocked">
                <Input
                  type="date"
                  // So the phone's own calendar does not offer last March for next
                  // March: a block in the past takes nothing off sale.
                  min={today()}
                  value={form.from}
                  onChange={(e) => setForm((f) => ({ ...f, from: e.target.value }))}
                />
              </Field>
              <Field label="Back on sale" hint="The morning it frees up, not the last night.">
                <Input
                  type="date"
                  min={addDays(today(), 1)}
                  value={form.to}
                  onChange={(e) => setForm((f) => ({ ...f, to: e.target.value }))}
                />
              </Field>
            </div>

            <Field label="Why?" hint="Shown only here. Maintenance, family, a private let.">
              <Input
                value={form.reason}
                onChange={(e) => setForm((f) => ({ ...f, reason: e.target.value }))}
              />
            </Field>
          </Fields>

          <p className="text-sm text-neutral-600">
            {span >= 1
              ? `${span} ${span === 1 ? 'night' : 'nights'} off sale.`
              : 'A block has to cover at least one night.'}
          </p>

          {/* Not `span < 1`: a cleared date field makes span NaN, and NaN < 1 is
              false, which left the button live for a request that could only
              be refused. */}
          <Button kind="primary" onClick={add} disabled={working || !form.roomId || !(span >= 1)}>
            {working ? 'Blocking…' : 'Take it off sale'}
          </Button>

          <Aside>
            A room that is booked, or that a guest is partway through paying for, is not blocked:
            you are told which, and nobody's stay is overridden. A guest who is paying holds the room
            for a few minutes only, so if they do not finish it comes back on sale, and you can block
            it then.
          </Aside>
        </Card>
      </Section>

      {blocks.length > 0 && (
        <Section title="Off sale this month">
          {blocks.map(({ room, block }) => (
            <Card key={block.id}>
              <div className="flex flex-wrap items-baseline justify-between gap-2">
                <span className="font-medium">{room.name}</span>
                <span className="text-sm text-neutral-600">
                  {formatDay(block.startsOn)} → back on sale {formatDay(block.endsOn)}
                </span>
              </div>
              {block.reason && <p className="text-sm text-neutral-600">{block.reason}</p>}
              <Button onClick={() => drop(block.id)} disabled={dropping !== null}>
                {dropping === block.id ? 'Putting it back…' : 'Put it back on sale'}
              </Button>
            </Card>
          ))}
        </Section>
      )}
    </>
  )
}

/**
 * What blocking every room did: one line when it blocked them all, and
 * otherwise how many, then each room left on sale with what has it. Not a red
 * error, because a room with a guest in it is the expected answer, not a fault.
 */
function BlockAllOutcome({ outcome }: { outcome: BlockedAll }) {
  const { blocked, skipped } = outcome
  const total = blocked.length + skipped.length

  if (skipped.length === 0) {
    return <Saved>Blocked every room.</Saved>
  }

  return (
    <div className="rounded-lg border border-amber-200 bg-amber-50 px-4 py-3 text-sm text-amber-950">
      <p className="font-medium">
        {blocked.length === 0
          ? 'No room was blocked:'
          : `Blocked ${blocked.length} of ${total} rooms. ${skipped.length === 1 ? 'This one was not:' : 'These were not:'}`}
      </p>
      <ul className="mt-1 list-disc pl-5">
        {skipped.map((room) => (
          <li key={room.roomId}>{room.why}</li>
        ))}
      </ul>
    </div>
  )
}
