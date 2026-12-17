import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { useNavigate } from 'react-router'

import type { Stay } from '../lib/api'
import { formatLong, nights } from '../lib/dates'
import { DateRangePicker } from './DateRangePicker'
import { buttonPrimary } from './ui'

/** The largest party any room sleeps. Beyond this nothing can be offered. */
const MAX_GUESTS = 4

/**
 * Where the calendar goes when it may not push the page around.
 *
 * It hangs off the bottom of the field like any dropdown, at every size. It
 * used to become a sheet pinned to the bottom of the viewport below a `roomy`
 * breakpoint, which put the panel in a different place on a phone than on a
 * monitor for no reason a guest could see — the field it belongs to was up the
 * screen and the panel was against the bottom edge.
 *
 * What the breakpoint was actually protecting against is real, though: the home
 * page cannot scroll, so a panel taller than the space under the field has a
 * bottom nobody can reach. `fit` below is that guard, done by measurement
 * instead — see it for why this is not a `max-h-[…]` class.
 *
 * **Nothing between this and the viewport may carry a `backdrop-filter`**: a
 * blurred ancestor becomes the containing block for fixed and absolute
 * descendants alike, and this would pin itself to the card it is escaping. See
 * Home.tsx.
 *
 * **Opaque here, though the picker itself is a tint.** Floating, it lies over
 * the page — the restaurant and events buttons, the footer — and through a 90%
 * fill their words showed between the lines of the note under the calendar,
 * on a phone where the panel reaches the footer. Inline on the search page
 * there is nothing under it but paper, and the tint is left alone.
 */
const floating =
  'absolute inset-x-0 top-full z-30 mt-2 overflow-y-auto overscroll-contain rounded-lg bg-sienna shadow-xl'

/** Breathing room between the bottom of the open calendar and the viewport. */
const gutter = 12

type Props = {
  initial?: Partial<Stay>
  /**
   * Float the calendar over the page instead of pushing what is under it down.
   * The home page needs it because it does not scroll; everywhere else the page
   * is a document and the picker is part of it.
   */
  overlay?: boolean
}

/**
 * Dates and party size.
 *
 * **The calendar starts closed, everywhere.** It used to be pinned open on the
 * home page, answering a question nobody had asked yet. Search opens it too: a
 * search with no dates has nothing to run, so the button opens the thing that
 * is missing rather than sitting greyed out with no explanation.
 */
export function SearchForm({ initial, overlay = false }: Props) {
  const navigate = useNavigate()

  const [checkin, setCheckin] = useState<string | null>(initial?.checkin ?? null)
  const [checkout, setCheckout] = useState<string | null>(initial?.checkout ?? null)
  const [guests, setGuests] = useState(initial?.guests ?? 2)
  const [open, setOpen] = useState(false)
  // Whether the calendar should take focus when it opens: yes from the
  // keyboard, where focus left behind on the button would leave the user
  // outside the thing they just opened.
  const [focusCalendar, setFocusCalendar] = useState(false)
  const panel = useRef<HTMLDivElement>(null)
  const form = useRef<HTMLDivElement>(null)
  const datesButton = useRef<HTMLButtonElement>(null)

  const complete = Boolean(checkin && checkout)

  // Follow the address when it changes under the form. The search page keeps
  // this form mounted from one search to the next, so back and forward between
  // two searches changed the results and left the later search's dates in the
  // field — and pressing Search then searched the wrong stay (SWEEPWEB-7).
  // Synced rather than remounted by key, so focus stays on the button that was
  // pressed.
  useEffect(() => {
    if (!initial?.checkin || !initial.checkout) return
    setCheckin(initial.checkin)
    setCheckout(initial.checkout)
    if (initial.guests) setGuests(initial.guests)
  }, [initial?.checkin, initial?.checkout, initial?.guests])

  /**
   * Give the open calendar exactly the room there is under the field.
   *
   * Only when it is overlaid — everywhere else the page is a document that
   * scrolls and the picker is part of it. On the home page, which does not
   * scroll, a panel that runs past the bottom of the viewport has a "Start
   * over" and a last week of dates that no gesture can bring into view.
   *
   * Measured rather than a `max-h-[calc(100dvh-…)]` class because the constant
   * such a class needs is how far down the field ends, and that is not one
   * number: it moves with the header, with the fields going from stacked to
   * side by side, and with the dates line wrapping once a range is chosen. Each
   * of those was a value somebody would have had to remember to re-measure.
   *
   * The panel's own top does not move when its height changes — it is pinned to
   * `top-full` — so reading the rect after setting the height is stable rather
   * than a feedback loop.
   */
  useLayoutEffect(() => {
    const el = panel.current
    if (!overlay || !el) return

    const fit = () => {
      const room = window.innerHeight - el.getBoundingClientRect().top - gutter
      el.style.maxHeight = `${Math.max(room, 0)}px`
    }

    fit()
    // Rotation, and the mobile address bar collapsing, both arrive as a resize.
    window.addEventListener('resize', fit)
    return () => window.removeEventListener('resize', fit)
  }, [open, overlay, complete])

  /** Close the calendar and put focus back on the field it belongs to. */
  function close() {
    setOpen(false)
    datesButton.current?.focus()
  }

  // A floating calendar closes on a click anywhere outside the form, as any
  // dropdown does. Inline (the search page) it is part of the page and stays.
  useEffect(() => {
    if (!open || !overlay) return
    const outside = (event: PointerEvent) => {
      if (!form.current?.contains(event.target as Node)) setOpen(false)
    }
    document.addEventListener('pointerdown', outside)
    return () => document.removeEventListener('pointerdown', outside)
  }, [open, overlay])

  function submit(fromKeyboard: boolean) {
    // Nothing to search for yet: show the calendar rather than refusing. This
    // is the "closed until Search is clicked" half of the picker's contract.
    // Focus follows it in only from the keyboard, as for the Dates button: a
    // tap that moved focus would scroll the panel to the day it landed on.
    if (!checkin || !checkout) {
      setFocusCalendar(fromKeyboard)
      setOpen(true)
      return
    }
    const query = new URLSearchParams({
      checkin,
      checkout,
      guests: String(guests),
    })
    navigate(`/search?${query}`)
  }

  return (
    // relative, so an overlaid calendar is positioned against the form rather
    // than against whatever ancestor happens to be positioned.
    // Escape closes the calendar from anywhere in the form, not only from a
    // day: opened with a tap, focus is still on the Dates button. The picker
    // handles its own Escape first and marks it handled.
    <div
      ref={form}
      className="relative flex flex-col gap-3"
      onKeyDown={(event) => {
        if (event.key === 'Escape' && open && !event.defaultPrevented) {
          event.preventDefault()
          close()
        }
      }}
      // Tabbing out of a floating calendar closes it, as a click outside it
      // does: left open, it covered the links the focus went on to (A11Y-3).
      // Only when the focus has gone somewhere, so switching to another window
      // and back leaves it as it was. Focus stays where Tab took it.
      onBlur={(event) => {
        const to = event.relatedTarget
        if (overlay && open && to && !form.current?.contains(to)) setOpen(false)
      }}
    >
      {/* Two columns on a phone with the dates spanning both, rather than three
          stacked rows: one field height saved on the screen with the least. */}
      <div className="grid grid-cols-2 gap-3 sm:grid-cols-[1fr_auto_auto]">
        <button
          ref={datesButton}
          type="button"
          // detail is 0 for a keyboard activation and the click count for a
          // pointer, which is what decides whether focus follows it in.
          onClick={(event) => {
            setFocusCalendar(event.detail === 0)
            setOpen((was) => !was)
          }}
          aria-expanded={open}
          className="col-span-2 rounded-lg border border-neutral-400 bg-white px-4 py-3 text-left outline-none hover:border-neutral-600 focus-visible:border-neutral-900 focus-visible:ring-2 focus-visible:ring-neutral-900 sm:col-span-1"
        >
          <span className="block text-xs uppercase tracking-wide text-neutral-500">Dates</span>
          {/* The same size as the party beside it, which is 16px for iOS's
              sake; the two values sat a size apart in one row of fields. */}
          <span className="block text-base">
            {complete ? (
              <>
                {formatLong(checkin!)} → {formatLong(checkout!)}{' '}
                <span className="text-neutral-500">
                  ({nights(checkin!, checkout!)} nights)
                </span>
              </>
            ) : (
              <span className="text-neutral-500">Add your dates</span>
            )}
          </span>
        </button>

        {/* The select has no outline of its own (it would draw inside the box),
            so the box shows the focus instead — keyboard focus on it was
            invisible. */}
        <label className="rounded-lg border border-neutral-400 bg-white px-4 py-3 focus-within:border-neutral-900 focus-within:ring-2 focus-within:ring-neutral-900">
          <span className="block text-xs uppercase tracking-wide text-neutral-500">Guests</span>
          {/*
            text-base rather than text-sm: iOS zooms the whole page in when a
            focused field's text is under 16px, and it does not zoom back out.
            The whole label is the tap target, so the control itself being short
            is fine — but the text has to be readable.
          */}
          <select
            className="w-full bg-transparent text-base outline-none"
            value={guests}
            onChange={(e) => setGuests(Number(e.target.value))}
          >
            {Array.from({ length: MAX_GUESTS }, (_, i) => i + 1).map((n) => (
              <option key={n} value={n}>
                {n} {n === 1 ? 'guest' : 'guests'}
              </option>
            ))}
          </select>
        </label>

        {/* Never disabled — with no dates it opens the calendar. */}
        <button
          type="button"
          onClick={(event) => submit(event.detail === 0)}
          className={buttonPrimary}
        >
          Search
        </button>
      </div>

      {open && (
        <div ref={panel} className={overlay ? floating : undefined}>
          <DateRangePicker
            checkin={checkin}
            checkout={checkout}
            guests={guests}
            focusOnOpen={focusCalendar}
            onClose={close}
            onChange={(from, to) => {
              setCheckin(from)
              setCheckout(to)
              // A completed range closes it: the dates are in the field above,
              // which is also where focus goes, rather than to the page itself
              // when the day that had it disappears.
              if (from && to) close()
            }}
          />
        </div>
      )}
    </div>
  )
}
