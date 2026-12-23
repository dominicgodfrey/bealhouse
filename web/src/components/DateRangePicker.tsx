import { useEffect, useMemo, useRef, useState, type KeyboardEvent } from 'react'

import { fetchCalendar } from '../lib/api'
import {
  addDays,
  addMonths,
  dayOfMonth,
  formatFull,
  formatMonth,
  monthGrid,
  startOfMonth,
  today,
} from '../lib/dates'
import { indexSpans } from '../lib/spans'
import { useAsync } from '../lib/useAsync'
import { TryAgain } from './Layout'
import { quietLink } from './ui'

/**
 * Column heads. Hidden from a screen reader, because every day already says its
 * own weekday in full ("Friday, January 29, 2027") and seven bare letters read
 * out as "S, M, T, W, T, F, S" tell nobody anything.
 */
const WEEKDAYS = ['S', 'M', 'T', 'W', 'T', 'F', 'S']

/** A day as it is read aloud: "Friday, January 29, 2027". */
const spoken = new Intl.DateTimeFormat('en-US', {
  timeZone: 'UTC',
  weekday: 'long',
  month: 'long',
  day: 'numeric',
  year: 'numeric',
})

function speak(date: string): string {
  return spoken.format(new Date(`${date}T00:00:00Z`))
}

/** The same day of the month `months` away, or that month's last day. */
function sameDayInMonth(date: string, months: number): string {
  const first = addMonths(startOfMonth(date), months)
  const last = addDays(addMonths(first, 1), -1)
  const same = first.slice(0, 8) + date.slice(8)
  return same > last ? last : same
}

/** How far ahead the picker will let a guest browse. */
const MONTHS_AHEAD = 12

/**
 * How many months are on screen at once.
 *
 * One on a phone. Two stacked was two thumb-scrolls of calendar inside a panel
 * that already scrolls, and the arrows — the obvious way to move — appeared to
 * skip a month, because tapping "next" replaced a pair. One month makes the
 * arrow mean what it looks like it means.
 *
 * A media query in JS rather than `hidden sm:block` on the second month,
 * because this number is also what bounds the "next" arrow: rendering two and
 * hiding one would stop a phone reaching the last month of the twelve.
 */
function useMonthsShown() {
  const query = '(min-width: 640px)'
  const [wide, setWide] = useState(() => window.matchMedia(query).matches)

  useEffect(() => {
    const mq = window.matchMedia(query)
    const onChange = () => setWide(mq.matches)
    mq.addEventListener('change', onChange)
    return () => mq.removeEventListener('change', onChange)
  }, [])

  return wide ? 2 : 1
}

type Props = {
  checkin: string | null
  checkout: string | null
  guests: number
  onChange: (checkin: string | null, checkout: string | null) => void
  /**
   * Escape. The form that opened the picker closes it and puts focus back on
   * the field it came from.
   */
  onClose?: () => void
  /**
   * Move focus into the calendar once it has loaded, so a keyboard user who
   * opened it is in it rather than still on the button that opened it.
   */
  focusOnOpen?: boolean
}

/**
 * The date picker, greyed from whole sellable spans rather than free nights.
 *
 * Two rules, both of which have to hold on the server as well and do:
 *
 *   - A date can be arrived on only if some ONE room can house the whole
 *     minimum stay starting there.
 *   - Once a check-in is chosen, the departures offered are the ones a room
 *     covering that check-in actually allows.
 *
 * Which is why the API hands over spans per room. Greying from the union of
 * free nights across seven rooms would offer ranges that no single room covers.
 */
export function DateRangePicker({
  checkin,
  checkout,
  guests,
  onChange,
  onClose,
  focusOnOpen = false,
}: Props) {
  const start = today()
  const shown = useMonthsShown()
  // The first month the arrows may land on: far enough back that the last month
  // on screen is the twelfth and no further. From the first of this month, not
  // from today: on the 31st, today plus eleven months is a date that does not
  // exist, which rolls into the month after and put a thirteenth month on
  // screen that nothing in it could be chosen from (SWEEPWEB-9).
  const thisMonth = startOfMonth(start)
  const lastMonth = addMonths(thisMonth, MONTHS_AHEAD - shown)

  const [month, setMonth] = useState(() => startOfMonth(checkin ?? start))

  const calendar = useAsync(
    () =>
      fetchCalendar({
        from: start,
        to: addMonths(start, MONTHS_AHEAD),
        guests,
      }),
    [guests],
  )

  const index = useMemo(() => indexSpans(calendar.data), [calendar.data])

  // Choosing a check-in clears the check-out, because the departures a room
  // allows depend on where the stay begins. Clicking a second date completes
  // the range only if it is one of them.
  const choosing: 'checkin' | 'checkout' = checkin && !checkout ? 'checkout' : 'checkin'
  const departures = useMemo(
    () => (choosing === 'checkout' && checkin ? index.departures(checkin) : new Set<string>()),
    [choosing, checkin, index],
  )

  function select(date: string) {
    if (choosing === 'checkout') {
      onChange(checkin, date)
    } else {
      onChange(date, null)
    }
  }

  function selectable(date: string): boolean {
    return choosing === 'checkout' ? departures.has(date) : index.arrivals.has(date)
  }

  const months = Array.from({ length: shown }, (_, i) => addMonths(month, i))

  /*
   * Keyboard: the calendar is one Tab stop, not sixty. The day that holds it is
   * `active`; the arrow keys move it a day or a week, Page Up and Page Down a
   * month, Home and End to the ends of the week — the date-grid pattern every
   * screen reader user already knows. Unavailable days can hold focus (and say
   * they are unavailable), because skipping them would make the arrows jump
   * unpredictably across a booked week.
   */
  const lastDay = addDays(addMonths(thisMonth, MONTHS_AHEAD), -1)
  const [moved, setActive] = useState<string | null>(null)
  // Until the keyboard has moved it: the check-in, or with nothing chosen the
  // first day a stay can begin rather than today, which is often booked.
  const firstArrival = useMemo(() => [...index.arrivals].sort()[0], [index])
  const active = moved ?? checkin ?? firstArrival ?? start
  const grid = useRef<HTMLDivElement>(null)
  const wantFocus = useRef(focusOnOpen)

  const lastShown = addMonths(month, shown - 1)
  // The tab stop has to be a day on screen; after the month arrows have moved
  // away from `active`, it is the first of the first month shown.
  const tabStop = startOfMonth(active) >= month && startOfMonth(active) <= lastShown ? active : month

  useEffect(() => {
    if (!wantFocus.current || !calendar.data || calendar.loading) return
    wantFocus.current = false
    grid.current?.querySelector<HTMLButtonElement>(`[data-date="${tabStop}"]`)?.focus()
    // `choosing` for "Start over", which takes its own button away.
  }, [tabStop, month, calendar.data, calendar.loading, choosing])

  function moveTo(date: string) {
    if (date < start) date = start
    if (date > lastDay) date = lastDay
    // Already the tab stop (the first or last day, or back to it from a day a
    // click left focus on): focus it here, since no render is coming to do it,
    // and a focus request left pending would fire on the next unrelated one.
    if (date === tabStop) {
      grid.current?.querySelector<HTMLButtonElement>(`[data-date="${date}"]`)?.focus()
      return
    }
    const m = startOfMonth(date)
    if (m < month) setMonth(m)
    else if (m > lastShown) setMonth(addMonths(m, -(shown - 1)))
    setActive(date)
    wantFocus.current = true
  }

  function onKey(event: KeyboardEvent<HTMLDivElement>) {
    // From the day that has focus. That is the tab stop, except after a click
    // on a day that cannot be chosen: the click focuses it without making it
    // the stop, and the arrows then have to move from the day that has focus
    // rather than jump back to the stop.
    const from = (event.target as HTMLElement).dataset.date ?? tabStop
    const weekday = new Date(`${from}T00:00:00Z`).getUTCDay()
    const moves: Record<string, () => string> = {
      ArrowLeft: () => addDays(from, -1),
      ArrowRight: () => addDays(from, 1),
      ArrowUp: () => addDays(from, -7),
      ArrowDown: () => addDays(from, 7),
      Home: () => addDays(from, -weekday),
      End: () => addDays(from, 6 - weekday),
      PageUp: () => sameDayInMonth(from, -1),
      PageDown: () => sameDayInMonth(from, 1),
    }
    // Only from a day: on the month arrows these keys are the arrows' own.
    const onDay = Boolean((event.target as HTMLElement).dataset.date)
    const move = onDay ? moves[event.key] : undefined
    if (move) {
      event.preventDefault()
      moveTo(move())
    } else if (event.key === 'Escape' && onClose) {
      event.preventDefault()
      onClose()
    }
  }

  return (
    // Same tint as the card it opens out of; a white panel hanging off a
    // coloured one read as a different control. 95 and not 90: the sentence
    // under the month is small grey type, and over the darkest part of a
    // photograph 90 left it just short of 4.5:1 (A11Y-10).
    <div className="rounded-lg border border-neutral-300 bg-sienna/95 p-4" onKeyDown={onKey}>
      {/* size-11 is 44px: the smallest thing a thumb reliably hits. These were
          28px, and a miss lands on a date. */}
      <div className="mb-3 flex items-center justify-between gap-2">
        <button
          type="button"
          className="flex size-11 shrink-0 items-center justify-center rounded text-base text-neutral-600 hover:bg-black/5 disabled:invisible"
          disabled={month <= thisMonth}
          onClick={() => setMonth(addMonths(month, -1))}
          aria-label="Previous month"
        >
          ←
        </button>
        {/* Announced when it changes, so choosing a check-in tells a screen
            reader user that the next date they pick is the check-out. */}
        <p className="text-sm font-medium" aria-live="polite">
          {choosing === 'checkout' ? 'Choose your check-out' : 'Choose your check-in'}
        </p>
        <button
          type="button"
          className="flex size-11 shrink-0 items-center justify-center rounded text-base text-neutral-600 hover:bg-black/5 disabled:invisible"
          disabled={month >= lastMonth}
          onClick={() => setMonth(addMonths(month, 1))}
          aria-label="Next month"
        >
          →
        </button>
      </div>

      {calendar.loading && (
        <p role="status" className="py-8 text-center text-sm text-neutral-500">
          Loading…
        </p>
      )}

      {calendar.error && (
        <div className="flex flex-col items-center gap-4 py-8">
          <p role="alert" className="text-center text-sm text-red-700">
            The calendar could not be loaded. {calendar.error.message}
          </p>
          <TryAgain onPress={calendar.reload} />
        </div>
      )}

      {/* Not while a new party size is being asked about: the old grid's free
          days are the old party's, and it used to sit under "Loading…" with
          them still clickable (SWEEPWEB-9). */}
      {calendar.data && !calendar.loading && (
        <>
          <div ref={grid} className="grid gap-4 sm:grid-cols-2">
            {months.map((m) => (
              <Month
                key={m}
                month={m}
                checkin={checkin}
                checkout={checkout}
                tabStop={tabStop}
                selectable={selectable}
                onSelect={(date) => {
                  setActive(date)
                  select(date)
                }}
              />
            ))}
          </div>

          {index.empty && (
            <p className="mt-3 text-center text-sm text-neutral-600">
              Nothing is available for {guests} {guests === 1 ? 'guest' : 'guests'} in the
              next year.
            </p>
          )}

          {/* The picker stops offering departures past the maximum stay, which
              without a word of explanation just looks like the calendar has
              run out. Longer stays are genuinely available — they are arranged
              with the owner rather than sold here (decision #27).

              Deliberately still not a link. There is a contact form on the home
              page now, but sending somebody out of a half-chosen date range to
              find it loses the dates they had picked — and the sentence is a
              note about a limit rather than a call to action. */}
          {index.maxStayNights > 0 && (
            <p className="mt-3 text-sm text-neutral-600">
              Stays of up to {index.maxStayNights} nights can be booked here. For anything
              longer, please contact the inn and we will do our best to accommodate your needs.
              {calendar.data?.lastArrival &&
                ` Arrivals can be booked online up to ${formatFull(calendar.data.lastArrival)}; for later dates, please contact the inn.`}
            </p>
          )}

          {choosing === 'checkout' && (
            <button
              type="button"
              className={`mt-3 ${quietLink}`}
              onClick={() => {
                // The button goes with the check-in it clears; focus goes back
                // to the calendar rather than to the page.
                wantFocus.current = true
                onChange(null, null)
              }}
            >
              Start over
            </button>
          )}
        </>
      )}
    </div>
  )
}

type MonthProps = {
  month: string
  checkin: string | null
  checkout: string | null
  tabStop: string
  selectable: (date: string) => boolean
  onSelect: (date: string) => void
}

function Month({ month, checkin, checkout, tabStop, selectable, onSelect }: MonthProps) {
  return (
    // Each month is boxed, which is what makes the grid readable while the
    // panel stays translucent: the border gives the dates an edge to sit
    // against, and the second layer of tint over the first puts the numbers on
    // something nearer opaque without the whole sheet going solid.
    <div className="rounded-lg border border-neutral-300 bg-sienna/60 p-3">
      <p className="mb-2 text-center text-sm font-medium">{formatMonth(month)}</p>

      <div className="grid grid-cols-7 gap-px" role="group" aria-label={formatMonth(month)}>
        {WEEKDAYS.map((day, i) => (
          <div key={i} aria-hidden="true" className="pb-1 text-center text-xs text-neutral-500">
            {day}
          </div>
        ))}

        {monthGrid(month).map((date, i) =>
          date === null ? (
            <div key={i} />
          ) : (
            <Day
              key={date}
              date={date}
              checkin={checkin}
              checkout={checkout}
              focusable={date === tabStop}
              selectable={selectable(date)}
              onSelect={onSelect}
            />
          ),
        )}
      </div>
    </div>
  )
}

type DayProps = {
  date: string
  checkin: string | null
  checkout: string | null
  focusable: boolean
  selectable: boolean
  onSelect: (date: string) => void
}

function Day({ date, checkin, checkout, focusable, selectable, onSelect }: DayProps) {
  const isEndpoint = date === checkin || date === checkout
  // The checkout date is not a night, so it caps the shaded range rather than
  // being inside it — the same half-open convention the database stores.
  const inRange = Boolean(checkin && checkout && date > checkin && date < checkout)

  let tone = 'text-neutral-300'
  if (isEndpoint) {
    tone = 'bg-neutral-900 font-medium text-white'
  } else if (inRange) {
    tone = 'bg-black/5 text-neutral-900'
  } else if (selectable) {
    tone = 'text-neutral-900 hover:bg-black/5'
  }

  // Said in full, with what the day is to this stay: "Friday, January 29,
  // 2027, check-in", "…, not available".
  let label = speak(date)
  if (date === checkin) label += ', check-in'
  else if (date === checkout) label += ', check-out'
  else if (inRange) label += ', in your stay'
  else if (!selectable) label += ', not available'

  // aria-disabled rather than disabled, so the arrow keys can rest on a booked
  // day and hear that it is booked. A click on one does nothing — including on
  // the chosen check-in while a check-out is being chosen, which used to make
  // a stay of no nights.
  return (
    <button
      type="button"
      data-date={date}
      tabIndex={focusable ? 0 : -1}
      onClick={() => selectable && onSelect(date)}
      aria-label={label}
      aria-pressed={isEndpoint}
      aria-disabled={!selectable}
      className={`aspect-square rounded text-sm focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-neutral-900 aria-disabled:cursor-not-allowed ${tone}`}
    >
      {dayOfMonth(date)}
    </button>
  )
}
