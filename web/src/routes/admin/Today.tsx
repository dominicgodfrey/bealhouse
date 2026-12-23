import { useEffect, useRef, useState } from 'react'
import { Link } from 'react-router'

import { fetchBoard } from '../../lib/console'
import { addDays, formatDay, today } from '../../lib/dates'
import { useConsoleAsync } from './Console'
import { Arriving, Button, Empty, Screen, Section, StayCard } from './ui'

/**
 * What is happening at the inn today: who arrives, who leaves, who is in a bed.
 *
 * The console's first screen because it is the only one anybody opens without a
 * reason. Everything else answers a question somebody already had; this answers
 * the one they have every morning.
 *
 * The date is a control rather than a clock read on load, so tonight's owner can
 * look at tomorrow — and so a phone in another timezone still shows the day at
 * the inn, which is the only "today" this system recognises.
 */
export function Today() {
  // The day chosen, or null for whichever day it is. Kept apart from the date,
  // so that a board left open overnight is the new day's in the morning and one
  // turned to a particular day stays there.
  const [chosen, setChosen] = useState<string | null>(null)
  const on = chosen ?? today()
  const setOn = (day: string) => setChosen(day === today() ? null : day)

  const board = useConsoleAsync(() => fetchBoard(on), [on])
  useWhenBack(board.reload)

  return (
    <Screen
      // The day is always written out, "Today" included: the owner checking
      // the board in the evening wants to see that it is still the right day.
      title={on === today() ? 'Today' : formatDay(on)}
      subtitle={
        <>
          {on === today() && `${formatDay(on)} · `}
          {board.data &&
            `Check-in from ${board.data.checkinTime} · check-out by ${board.data.checkoutTime}`}
        </>
      }
      actions={
        <div className="flex gap-2">
          <Button label="The day before" onClick={() => setOn(addDays(on, -1))}>
            ←
          </Button>
          <Button onClick={() => setOn(today())} disabled={on === today()}>
            Today
          </Button>
          <Button label="The day after" onClick={() => setOn(addDays(on, 1))}>
            →
          </Button>
        </div>
      }
    >
      <Arriving what="today" answer={board} />

      {board.data && (
        <>
          {/*
            The two counts that are about somewhere else entirely, carried on
            this response because this is the screen that gets opened. A flag
            nobody navigates to is a flag found a week late — and a refused card
            is money the inn is owed.
          */}
          {board.data.flagged > 0 && (
            <Link
              to="/admin/bookings?flagged=true"
              className="rounded-lg border border-red-300 bg-red-50 px-4 py-3 text-sm font-medium text-red-900"
            >
              {board.data.flagged === 1
                ? '1 booking has a refused card'
                : `${board.data.flagged} bookings have refused cards`}{' '}
              · open them →
            </Link>
          )}

          {board.data.newInquiries > 0 && (
            <Link
              to="/admin/inquiries"
              className="rounded-lg border border-neutral-300 bg-white px-4 py-3 text-sm font-medium"
            >
              {/* The count is of the whole inbox, the contact form's messages
                  as well as the events page's, so it is not called "event". */}
              {board.data.newInquiries === 1
                ? '1 new message'
                : `${board.data.newInquiries} new messages`}{' '}
              · read them →
            </Link>
          )}

          <Section title="Arriving">
            {board.data.arrivals.length === 0 ? (
              <Empty>Nobody arrives today.</Empty>
            ) : (
              board.data.arrivals.map((stay) => <StayCard key={stay.code} stay={stay} contact />)
            )}
          </Section>

          <Section title="Leaving">
            {board.data.departures.length === 0 ? (
              <Empty>Nobody leaves today.</Empty>
            ) : (
              board.data.departures.map((stay) => <StayCard key={stay.code} stay={stay} contact />)
            )}
          </Section>

          {/* Mid-stay only: tonight's arrivals are in the list above, so with
              anyone arriving "no rooms are occupied tonight" was untrue. */}
          <Section title="Staying on">
            {board.data.inHouse.length === 0 ? (
              <Empty>
                {board.data.arrivals.length > 0
                  ? 'Nobody else is mid-stay.'
                  : 'No rooms are occupied tonight.'}
              </Empty>
            ) : (
              board.data.inHouse.map((stay) => <StayCard key={stay.code} stay={stay} contact />)
            )}
          </Section>
        </>
      )}
    </Screen>
  )
}

/**
 * Runs `reload` when the owner comes back to the screen, which a phone does
 * without loading the page again, and when the day turns under a screen that
 * was never left.
 */
function useWhenBack(reload: () => void) {
  const latest = useRef({ reload, drawn: today() })
  useEffect(() => {
    latest.current = { reload, drawn: today() }
  })

  useEffect(() => {
    const back = () => document.visibilityState === 'visible' && latest.current.reload()
    const turned = setInterval(() => today() !== latest.current.drawn && back(), 60_000)
    document.addEventListener('visibilitychange', back)
    return () => {
      clearInterval(turned)
      document.removeEventListener('visibilitychange', back)
    }
  }, [])
}
