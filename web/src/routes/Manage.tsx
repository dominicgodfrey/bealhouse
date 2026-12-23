import { useEffect, useRef, useState } from 'react'
import { Link, useParams, useSearchParams } from 'react-router'

import { ErrorNote, ErrorPage, Layout, Loading } from '../components/Layout'
import { BookedStay } from '../components/BookedStay'
import { PriceBreakdown } from '../components/PriceBreakdown'
import { buttonDanger, buttonSecondary, quietLink, reference } from '../components/ui'
import {
  ApiError,
  cancelBooking,
  confirmationPdfUrl,
  fetchManagedBooking,
  type ManagedBooking,
  type RefundPreview,
} from '../lib/api'
import { useConfirmFocus } from '../lib/focus'
import { formatCents } from '../lib/money'
import { useAsync } from '../lib/useAsync'

/**
 * The guest's own page for a booking, reached from the link in their
 * confirmation (decision #19).
 *
 * The token in the URL is what authorises this: a booking code is short enough
 * to read out over the phone and is not a secret. Everything here goes back to
 * the server with it, and nothing is decided in the browser — the refund shown
 * is the server's arithmetic, and cancelling asks the server to do it again
 * rather than sending it the figure from this page.
 */
export function Manage() {
  const { code = '' } = useParams()
  const [params] = useSearchParams()
  const token = params.get('t') ?? ''

  const managed = useAsync(() => fetchManagedBooking(code, token), [code, token])
  const [cancelled, setCancelled] = useState<RefundPreview | null>(null)
  // The booking as it stood after a cancel that did not answer, or was refused.
  const [reread, setReread] = useState<ManagedBooking | null>(null)

  if (managed.loading) return <Layout title="Your booking"><Loading what="your booking" /></Layout>
  if (managed.error)
    return (
      <Layout title="Your booking">
        <ErrorPage heading="Your booking" error={managed.error} onAgain={managed.reload}>
          <Link to="/" className={`self-start ${quietLink}`}>
            Back to the inn
          </Link>
        </ErrorPage>
      </Layout>
    )
  const current = reread ?? managed.data
  if (!current) return null

  const { booking, refund } = current
  const room = booking.rooms[0]

  // Only a stay that is still going ahead has a payment schedule to show. A
  // cancelled one, whether just now on this page or earlier, would otherwise
  // go on announcing a charge under the note saying it was cancelled.
  const isCancelled = cancelled !== null || booking.status === 'cancelled'
  const live = !isCancelled && (booking.status === 'confirmed' || booking.status === 'pending')

  return (
    <Layout title="Your booking">
      <div className="flex max-w-2xl flex-col gap-6">
        <header className="flex flex-col gap-2">
          <h1 className="text-2xl font-semibold tracking-tight">Your booking</h1>
          <p className="text-sm text-neutral-600">
            Booking reference <span className={reference}>{booking.code}</span>
          </p>
        </header>

        {cancelled ? (
          <Cancelled refund={cancelled} />
        ) : (
          current.reason && <Reason text={current.reason} announced={reread !== null} />
        )}

        <section className="flex flex-col gap-4 rounded-lg border border-sienna-line bg-sienna p-4">
          <BookedStay booking={booking} />

          <PriceBreakdown
            quote={booking.quote}
            nightlyCents={room?.nightlyCents ?? []}
            checkin={booking.checkin}
            payment={live ? booking : undefined}
          />

          {/* A stay cancelled before this visit, reached again from the
              cancellation email: the note above said "any refund due" and no
              figure, which is the one thing the guest came back to check
              (WALK-4). The same figures the cancel panel showed. "Refund",
              not "Refunded": the figure counts refunds still queued for the
              processor as well as those it has sent. */}
          {booking.status === 'cancelled' && !cancelled && refund.paidCents > 0 && (
            <div className="mt-2 flex flex-col gap-2 rounded-lg bg-white/60 p-3 text-sm tabular-nums">
              <dl className="flex flex-col gap-1">
                <Row label="Paid" value={formatCents(refund.paidCents)} />
                <Row
                  label="Refund to your card"
                  value={formatCents(refund.alreadyRefundedCents)}
                  strong
                />
              </dl>
              {refund.alreadyRefundedCents > 0 && (
                <p className="text-neutral-600">{refundTiming}</p>
              )}
            </div>
          )}
        </section>

        {/*
          A plain anchor, not a fetch: the browser's own download handling is
          what puts this in a guest's files, and it carries the same token the
          endpoint behind it asks for.
        */}
        <a
          href={confirmationPdfUrl(code, token)}
          className={`self-start ${quietLink}`}
        >
          {isCancelled ? 'Download cancellation record (PDF)' : 'Download confirmation (PDF)'}
        </a>

        {current.cancellable && !cancelled && (
          <CancelPanel
            code={code}
            token={token}
            refund={refund}
            onCancelled={setCancelled}
            onReread={setReread}
          />
        )}

        <Link to="/" className={`self-start ${quietLink}`}>
          Back to the inn
        </Link>
      </div>
    </Layout>
  )
}

/**
 * The refund, then the button.
 *
 * In that order and never the other way round: what a guest gets back depends on
 * which side of seven days they are (decision #9), and a cancel button that did
 * not say so first would be one people press and then telephone about.
 */
function CancelPanel({
  code,
  token,
  refund,
  onCancelled,
  onReread,
}: {
  code: string
  token: string
  refund: RefundPreview
  onCancelled: (r: RefundPreview) => void
  /** What the booking says now, read again because cancelling it failed. */
  onReread: (now: ManagedBooking) => void
}) {
  const [confirming, setConfirming] = useState(false)
  const [working, setWorking] = useState(false)
  const [error, setError] = useState<Error | null>(null)
  const { root, press } = useConfirmFocus(confirming)

  async function submit() {
    setWorking(true)
    setError(null)
    try {
      onCancelled(await cancelBooking(code, token, refund.refundCents))
    } catch (err) {
      // Whether it was cancelled is not in the failure: the answer to a cancel
      // that worked can be lost, and the next press is then refused as already
      // done. Nothing is said before the booking has been read again. If it is
      // cancelled the page says so and this panel goes.
      const now = await fetchManagedBooking(code, token).catch(() => null)
      if (now) onReread(now)
      if (now && !now.cancellable) return

      if (now && err instanceof ApiError && err.status === 409) {
        // The refund moved since the page loaded: the clock crossed into the
        // last seven days, or the inn sent a refund. The current figures are
        // here now, and taking the confirmation away means the new amount is
        // read before it can be agreed to. Before, the old figure stayed and
        // every further press was refused the same way (SWEEPWEB-4).
        press()
        setConfirming(false)
        setError(
          new Error(
            'Nothing has been cancelled. What cancelling refunds has changed since this page ' +
              'was opened, and the figures here are the current ones.',
          ),
        )
      } else {
        setError(err instanceof Error ? err : new Error('The booking could not be cancelled'))
      }
    } finally {
      setWorking(false)
    }
  }

  return (
    <section className="flex flex-col gap-3 rounded-lg border border-sienna-line bg-sienna p-4">
      <h2 className="font-medium">Cancel this booking</h2>

      <dl className="flex flex-col gap-1 text-sm tabular-nums">
        <Row label="Paid so far" value={formatCents(refund.paidCents)} />
        {/* Only when something has gone back already, such as a goodwill
            refund: without it the rows do not add up and the guest is left
            looking for the difference. */}
        {refund.alreadyRefundedCents > 0 && (
          <Row label="Already refunded" value={formatCents(refund.alreadyRefundedCents)} />
        )}
        <Row label="We would keep" value={formatCents(refund.retainedCents)} />
        <Row label="Refund to your card" value={formatCents(refund.refundCents)} strong />
      </dl>

      {/*
        A stay booked by telephone may have had nothing paid on it, and then
        neither sentence about the money is true: there is no deposit to
        forfeit and nothing for the processor to have kept.
      */}
      <p className="text-sm text-neutral-600">
        {refund.paidCents === 0
          ? 'Nothing has been paid on this booking, so cancelling it costs nothing.'
          : refund.late
            ? 'Cancelling within seven days of arrival forfeits the deposit.'
            : 'Cancelling this far ahead refunds everything paid, less what the card processor kept.'}
      </p>

      {error && <ErrorNote error={error} />}

      <div ref={root} className="flex flex-col">
        {confirming ? (
          <div className="flex flex-col gap-2 sm:flex-row">
            <button
              type="button"
              onClick={submit}
              disabled={working}
              className={buttonDanger}
            >
              {working ? 'Cancelling…' : `Yes, cancel and refund ${formatCents(refund.refundCents)}`}
            </button>
            <button
              type="button"
              onClick={() => {
                press()
                setConfirming(false)
              }}
              disabled={working}
              className={buttonSecondary}
            >
              Keep my booking
            </button>
          </div>
        ) : (
          <button
            type="button"
            onClick={() => {
              press()
              setConfirming(true)
            }}
            className={`self-start ${buttonSecondary}`}
          >
            Cancel this booking
          </button>
        )}
      </div>
    </section>
  )
}

/**
 * Why a stay cannot be cancelled, one already cancelled included.
 *
 * `announced` when it has just replaced the cancel panel, after a cancel whose
 * answer was lost: the button that was pressed has gone, so focus comes here, as
 * it does to the note below (SWEEPWEB-4).
 */
function Reason({ text, announced }: { text: string; announced: boolean }) {
  const note = useRef<HTMLParagraphElement>(null)
  useEffect(() => {
    if (announced) note.current?.focus()
  }, [announced])

  return (
    <p
      ref={note}
      role="status"
      tabIndex={-1}
      className="rounded-lg border border-amber-200 bg-amber-50 px-4 py-3 text-sm text-amber-900 outline-none"
    >
      {text}
    </p>
  )
}

/**
 * What a guest sees the moment it is done.
 *
 * The money is returned by a queued job rather than by the request that
 * cancelled the stay, so this says the refund is on its way rather than that it
 * has landed — which is also true of the days a card takes to show it.
 *
 * The terms are named rather than pointed at: the panel that showed them goes
 * away the moment the stay is cancelled, so "the terms above" pointed at
 * nothing.
 */
function Cancelled({ refund }: { refund: RefundPreview }) {
  // The button that was pressed has gone with its panel. Focus comes here, and
  // the note is a status, so a screen reader says the stay is cancelled rather
  // than nothing at all (SWEEPWEB-4).
  const note = useRef<HTMLParagraphElement>(null)
  useEffect(() => note.current?.focus(), [])

  return (
    <p
      ref={note}
      role="status"
      tabIndex={-1}
      className="rounded-lg border border-green-200 bg-green-50 px-4 py-3 text-sm text-green-900 outline-none"
    >
      Your booking is cancelled.{' '}
      {refund.refundCents > 0
        ? `${formatCents(refund.refundCents)} is on its way back to the card you paid with. ${refundTiming}`
        : refund.paidCents === 0
          ? 'Nothing had been paid, so there is nothing to refund.'
          : 'Nothing is being refunded, in line with the cancellation terms you booked with.'}{' '}
      We have emailed you a copy.
    </p>
  )
}

/**
 * How long a refund takes to show, in the cancellation email's own words: the
 * page said "a few days" and the email "5 to 10 business days", and a guest
 * with both in front of them is left wondering which to believe.
 */
const refundTiming = 'Banks usually take 5 to 10 business days to show it.'

function Row({ label, value, strong }: { label: string; value: string; strong?: boolean }) {
  return (
    <div className="flex justify-between">
      <dt className={strong ? 'font-medium' : 'text-neutral-600'}>{label}</dt>
      <dd className={strong ? 'font-medium' : ''}>{value}</dd>
    </div>
  )
}
