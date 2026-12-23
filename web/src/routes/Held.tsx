import { useEffect, useState } from 'react'
import { Link, useParams, useSearchParams } from 'react-router'

import { ErrorPage, Layout, Loading } from '../components/Layout'
import { BookedStay } from '../components/BookedStay'
import { PriceBreakdown } from '../components/PriceBreakdown'
import { buttonPrimary, quietLink, reference } from '../components/ui'
import { ApiError, fetchBooking, serverNow, type Booking } from '../lib/api'
import { formatCents } from '../lib/money'
import { staySearch } from '../lib/stay'
import { useAsync } from '../lib/useAsync'
import { NotFoundNote } from './NotFound'

/** How often the page asks whether the webhook has landed yet. */
const POLL_MS = 1500

/**
 * How long to keep asking before saying so.
 *
 * A webhook normally arrives in under a second. Past this the honest thing is
 * to stop spinning and tell the guest what is true: the payment went through,
 * the booking will catch up, and nothing is lost — rather than a spinner that
 * implies something is still happening in this tab.
 */
const POLL_TIMEOUT_MS = 30_000

/** What Stripe adds to the address when it sends a guest back here. */
const STRIPE_RETURN = ['redirect_status', 'payment_intent', 'payment_intent_client_secret']

/**
 * The booking, at every stage it can be in.
 *
 * Held, paid for, or run out. The interesting case is the middle one: a guest
 * arriving here from Stripe has paid, but the stay is confirmed by the webhook
 * rather than by this redirect (ARCHITECTURE.md, step 6), so for a moment the
 * money has moved and the booking has not caught up. That gap is real and this
 * page waits it out rather than pretending either way.
 */
export function Held() {
  const { code = '' } = useParams()
  const [params, setParams] = useSearchParams()
  const booking = useAsync(() => fetchBooking(code), [code])

  // Stripe appends this on its way back. Its presence is what tells the page a
  // payment is in flight and worth waiting for; without it a pending booking is
  // just a hold somebody has not paid yet.
  const returning = params.get('redirect_status') === 'succeeded'
  // Nor is the first answer needed to start: a guest whose card has just been
  // charged and whose connection dropped is waiting for the same thing. Only a
  // booking that does not exist is not worth waiting for.
  const notFound = booking.error instanceof ApiError && booking.error.status === 404
  const waiting = returning && !notFound && (booking.data ? awaitingMoney(booking.data) : !!booking.error)
  const settled = usePollUntilSettled(code, waiting)

  // The address says "a payment was just made" for as long as anybody keeps it,
  // and a phone reopens old tabs. Left there, a guest whose balance was refused
  // weeks later opened the same tab and read that their payment had gone through
  // and nothing more was needed. So once the booking has caught up, what Stripe
  // added comes off, the payment's client secret with it. Not before: a reload
  // while the webhook is late must go on waiting for it.
  const latest = settled.booking ?? booking.data
  const caughtUp = returning && !!latest && !awaitingMoney(latest)
  useEffect(() => {
    if (!caughtUp) return
    const rest = new URLSearchParams(params)
    for (const name of STRIPE_RETURN) rest.delete(name)
    setParams(rest, { replace: true })
  }, [caughtUp, params, setParams])

  // Ticks here rather than in the countdown, because a hold running out
  // changes the heading, the button and the money panel together (WALK-2).
  // Every second while there is a hold, so the countdown moves. What is left
  // is read fresh from the clock below rather than kept in state, so the first
  // render with the booking in it is never a stale zero.
  useEverySecond(!!latest?.holdExpiresAt)

  if (booking.loading) return <Layout title="Your booking"><Loading what="your booking" /></Layout>
  // A reference that names no booking — mistyped, or a link cut short — gets
  // the same page as any other address that names nothing, with a way on,
  // rather than "No such booking." and nothing else (SWEEPWEB-21).
  if (notFound) {
    return (
      <Layout title="Booking not found">
        <NotFoundNote
          heading="We could not find that booking"
          text="The booking reference in the address may have a typo in it."
        />
      </Layout>
    )
  }
  // Back from paying, and the booking cannot be read yet: what happens after
  // paying, without the booking under it, until a read works.
  if (!latest && returning)
    return (
      <Layout title="Your booking">
        <div className="flex max-w-2xl flex-col gap-6">
          <BookingHeader heading="Finishing your booking" code={code} />
          <div role="status" className="flex flex-col">
            <PaymentReceived timedOut={settled.timedOut} text="Payment received. Updating your booking…" />
          </div>
          <Link to="/" className={`self-start ${quietLink}`}>
            Back to the inn
          </Link>
        </div>
      </Layout>
    )
  if (!latest && booking.error)
    return (
      <Layout title="Your booking">
        <ErrorPage heading="Your booking" error={booking.error} onAgain={booking.reload}>
          <Link to="/" className={`self-start ${quietLink}`}>
            Back to the inn
          </Link>
        </ErrorPage>
      </Layout>
    )
  if (!latest) return null

  const held = latest
  const room = held.rooms[0]
  const awaitingWebhook = returning && awaitingMoney(held)
  // Still pending, with its hold past its expiry or gone altogether. Only a
  // hold holds the room: one whose payment was opened leaves the booking
  // pending for the grace after it (payment_grace_minutes), and the answer then
  // carries no expiry at all. That is a hold that has run out, not one without
  // a countdown.
  const remaining = secondsUntil(held.holdExpiresAt)
  const lapsed = held.status === 'pending' && !awaitingWebhook && remaining <= 0

  return (
    <Layout title="Your booking">
      <div className="flex max-w-2xl flex-col gap-6">
        <BookingHeader
          heading={lapsed ? 'Your hold has run out' : heading(held, awaitingWebhook)}
          code={held.code}
        />

        {/*
          One status region for what happens after paying, there from the
          moment the page opens, so that "Your stay is confirmed" replacing
          "Payment received" is read out (A11Y-9). Empty, and so hidden, when
          neither applies.
        */}
        <div role="status" className="flex flex-col empty:hidden">
          {awaitingWebhook && (
            <PaymentReceived
              timedOut={settled.timedOut}
              text={
                held.status === 'pending'
                  ? 'Payment received. Confirming your booking…'
                  : 'Payment received. Updating your booking…'
              }
            />
          )}

          {held.status === 'confirmed' && !awaitingWebhook && (
            <p className="rounded-lg border border-green-200 bg-green-50 px-4 py-3 text-sm text-green-900">
              {/* Where to go next time: this page has no cancel button, and
                  nothing here said where one is (WALK-3). */}
              Your stay is confirmed. A confirmation email is on its way, with a link to view or
              cancel your booking later.
            </p>
          )}
        </div>

        {held.status === 'pending' && !awaitingWebhook && (
          <HoldAndPay held={held} remaining={remaining} />
        )}

        {held.status === 'expired' && !awaitingWebhook && (
          // Not "nothing was charged": a payment still on its way when the hold
          // ran out can land later and confirm the stay if the room is still
          // free (decision #24), and the confirmation email is what says so.
          <>
            <p className="rounded-lg border border-amber-200 bg-amber-50 px-4 py-3 text-sm text-amber-900">
              This hold ran out and the room has gone back on sale. If your payment went through,
              we will email your confirmation in a few minutes. Otherwise, nothing was charged.
            </p>
            {/* The way on from here is the same stay, asked about again. The
                only link used to be the front page, where the dates had to be
                chosen from scratch (SWEEPWEB-16). */}
            <Link
              to={`/search?${staySearch(held)}`}
              className={`self-start ${buttonPrimary}`}
            >
              See what is free for these dates
            </Link>
          </>
        )}

        {held.status === 'cancelled' && (
          <p className="rounded-lg border border-amber-200 bg-amber-50 px-4 py-3 text-sm text-amber-900">
            This booking was cancelled and nothing more will be charged. Any refund due goes
            back to the card you paid with.
          </p>
        )}

        <section className="flex flex-col gap-4 rounded-lg border border-sienna-line bg-sienna p-4">
          <BookedStay booking={held} />

          <PriceBreakdown
            quote={held.quote}
            nightlyCents={room?.nightlyCents ?? []}
            checkin={held.checkin}
            // Only a stay still going ahead has a schedule; a cancelled or
            // expired one must not say a charge is coming, and a balance just
            // paid and not yet recorded must not read as still owed.
            payment={
              (held.status === 'pending' && !lapsed) ||
              (held.status === 'confirmed' && !awaitingWebhook)
                ? held
                : undefined
            }
          />
        </section>

        <Link to="/" className={`self-start ${quietLink}`}>
          Back to the inn
        </Link>
      </div>
    </Layout>
  )
}

function BookingHeader({ heading, code }: { heading: string; code: string }) {
  return (
    <header className="flex flex-col gap-2">
      <h1 className="text-2xl font-semibold tracking-tight">{heading}</h1>
      <p className="text-sm text-neutral-600">
        Booking reference <span className={reference}>{code}</span>
      </p>
    </header>
  )
}

/** Between paying and the booking catching up. `text` while still asking. */
function PaymentReceived({ timedOut, text }: { timedOut: boolean; text: string }) {
  if (!timedOut)
    return <p className="rounded-lg border border-sienna-line bg-sienna px-4 py-3 text-sm">{text}</p>

  // Deliberately not an error. The payment succeeded — Stripe said so on the
  // way back — and the booking will catch up when the webhook is delivered or
  // retried. Telling a guest who has just been charged that something went
  // wrong would be both alarming and untrue.
  return (
    <p className="rounded-lg border border-amber-200 bg-amber-50 px-4 py-3 text-sm text-amber-900">
      Your payment went through and we are still finishing your booking. Nothing more is needed
      from you. Your confirmation email will arrive shortly. Keep the reference above if you would
      like to check with us.
    </p>
  )
}

/**
 * Whether a payment the guest has just made is still to show on the booking.
 *
 * A hold waiting to be confirmed, or a confirmed stay that still owes money
 * with no charge scheduled to take it: a telephone booking or a refused
 * balance, paid from an emailed link that brings the guest back here. Without
 * the second, a guest who has just paid would read that it is still to pay.
 *
 * An expired hold too. A guest can be so long over the card form that the
 * booking has lapsed by the time they pay, and the payment then confirms it or
 * is sent back (decision #24): never does it stay expired. Told that the hold
 * ran out and offered other rooms, somebody just charged might book twice.
 */
function awaitingMoney(booking: Booking): boolean {
  if (booking.status === 'pending' || booking.status === 'expired') return true
  return (
    booking.status === 'confirmed' &&
    !booking.balanceChargeOn &&
    booking.paidCents < booking.quote.totalCents
  )
}

function heading(booking: Booking, awaitingWebhook: boolean): string {
  if (awaitingWebhook) return 'Finishing your booking'
  if (booking.status === 'pending') return 'Your room is held'
  return 'Your booking'
}

/**
 * Waits for the webhook to catch up with the payment.
 *
 * The redirect back from Stripe is not what confirms a booking — a guest who
 * closes the tab has still paid, so the webhook has to be the thing that
 * decides. The consequence is this gap, usually well under a second, in which
 * the money has moved and the booking still says pending.
 *
 * Polling rather than anything cleverer: it is a handful of requests over a few
 * seconds on one page, and a websocket to carry them would be a great deal of
 * machinery for a wait most guests never see.
 */
function usePollUntilSettled(code: string, active: boolean) {
  const [booking, setBooking] = useState<Booking | null>(null)
  const [timedOut, setTimedOut] = useState(false)

  useEffect(() => {
    if (!active) return

    let running = true
    const startedAt = Date.now()

    const timer = setInterval(async () => {
      if (!running) return

      // Past the limit it asks once more before giving up. A phone that locked
      // on "Payment received" wakes long past it, having asked nothing since,
      // and the stay was usually confirmed while it slept. Stopped first, so a
      // slow answer to the last question does not let another start.
      const last = Date.now() - startedAt > POLL_TIMEOUT_MS
      if (last) clearInterval(timer)

      try {
        const latest = await fetchBooking(code)
        if (!running) return
        // Two answers can cross on a slow connection; the caught-up one stays.
        setBooking((was) => (was && !awaitingMoney(was) ? was : latest))
        if (!awaitingMoney(latest)) clearInterval(timer)
      } catch {
        // Swallowed on purpose. The guest has already been charged, so a
        // transient failure to read the booking back is worth another try
        // rather than an error page; the limit above is what ends the wait.
      }
      if (last && running) setTimedOut(true)
    }, POLL_MS)

    return () => {
      running = false
      clearInterval(timer)
    }
  }, [code, active])

  return { booking, timedOut }
}

/**
 * How long the hold has left, and the button that pays for it.
 *
 * Counts down from the server's expiry rather than from a duration, so a guest
 * who leaves the tab open and comes back sees the truth instead of a timer that
 * paused with them.
 *
 * Once it reaches nothing the pay button goes, and it stays gone when the hold
 * itself has been swept away and there is no expiry left to count to. The room
 * is back on sale, so the pay page may only refuse, and a guest pressing "Pay"
 * was sent there and then back here, round and round (WALK-2). The way on is
 * the expired page's own: the same stay, asked about again.
 */
function HoldAndPay({ held, remaining }: { held: Booking; remaining: number }) {
  // An alert, so the moment it runs out is read out; the ticking countdown is
  // deliberately not (A11Y-9).
  if (remaining <= 0) {
    return (
      <>
        <p
          role="alert"
          className="rounded-lg border border-amber-200 bg-amber-50 px-4 py-3 text-sm text-amber-900"
        >
          Your hold has run out and the room is back on sale.
        </p>
        <Link to={`/search?${staySearch(held)}`} className={`self-start ${buttonPrimary}`}>
          See what is free for these dates
        </Link>
      </>
    )
  }

  return (
    <>
      <Countdown remaining={remaining} />
      {/* The amount on the button: the panel below says it too, but under
          the fold on a phone, and this is the press that spends. */}
      <Link to={`/bookings/${held.code}/pay`} className={buttonPrimary}>
        {held.chargeNowCents > 0
          ? `Pay ${formatCents(held.chargeNowCents)} and confirm`
          : 'Pay and confirm'}
      </Link>
    </>
  )
}

function Countdown({ remaining }: { remaining: number }) {
  const minutes = Math.floor(remaining / 60)
  const seconds = remaining % 60

  // Minutes and seconds in words. "Held for 14:18" read as a time of day, two
  // in the afternoon, and said nothing about the room not being booked yet
  // (WALK-2).
  return (
    <p className="rounded-lg border border-sienna-line bg-sienna px-4 py-3 text-sm">
      We are holding this room for you for{' '}
      <span className="font-medium tabular-nums whitespace-nowrap">
        {minutes} min {String(seconds).padStart(2, '0')} s
      </span>
      .{' '}
      <span className="text-neutral-600">
        Nobody else can book it in that time, and it is yours once you pay.
      </span>
    </p>
  )
}

/** Renders the page again every second while there is a hold to count down. */
function useEverySecond(on: boolean) {
  const [, setTick] = useState(0)

  useEffect(() => {
    if (!on) return
    const tick = setInterval(() => setTick((n) => n + 1), 1000)
    return () => clearInterval(tick)
  }, [on])
}

function secondsUntil(iso?: string): number {
  if (!iso) return 0
  // By the server's clock, which set the expiry, rather than the device's.
  return Math.max(0, Math.round((new Date(iso).getTime() - serverNow()) / 1000))
}
