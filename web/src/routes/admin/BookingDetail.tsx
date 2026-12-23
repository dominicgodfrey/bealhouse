import { useState } from 'react'
import { Link, useLocation, useParams } from 'react-router'

import {
  cancelStay,
  fetchStay,
  refundStay,
  requestPayment,
  type BookingDetail as Detail,
} from '../../lib/console'
import { ApiError } from '../../lib/api'
import { formatInstant } from '../../lib/admin'
import { formatDay, formatStay } from '../../lib/dates'
import { useConfirmFocus } from '../../lib/focus'
import { ErrorNote, Loading } from '../../components/Layout'
import { useConsole, useConsoleAsync } from './Console'
import type { CardTaken } from './Collect'
import {
  Aside,
  Button,
  ButtonLink,
  Card,
  Empty,
  Field,
  Input,
  Money,
  Saved,
  Screen,
  Section,
  StatusPill,
  inputToCents,
  refused,
  report,
} from './ui'

/**
 * One reservation, opened.
 *
 * Two ways money leaves from this page, and they are deliberately different
 * shapes: cancelling runs decision #9's policy and shows the number before
 * asking, while a manual refund is an amount somebody typed. Bending the policy
 * quietly would make the two indistinguishable afterwards, and the ledger is
 * what an owner reaches for when a charge is disputed.
 */
export function BookingDetail() {
  const { code = '' } = useParams()
  const { refresh } = useConsole()

  // Set when the card form has just taken a payment for this booking.
  const cardTaken = (useLocation().state as CardTaken | null) ?? null

  const booking = useConsoleAsync(() => fetchStay(code), [code])

  return (
    <Screen
      title={booking.data?.stay.guestName ?? code}
      subtitle={
        <>
          <span className="font-mono">{code}</span>
          {booking.data && (
            <>
              {' · '}
              <StatusPill status={booking.data.stay.status} />
            </>
          )}
        </>
      }
      actions={<ButtonLink to="/admin/bookings">All bookings</ButtonLink>}
    >
      {booking.loading && !booking.data && <Loading what="the booking" />}
      {booking.error && <ErrorNote error={booking.error} />}

      {booking.data && (
        <>
          <Stay detail={booking.data} />
          <Quote detail={booking.data} />
          <Collecting
            detail={booking.data}
            cardTaken={cardTaken}
            onCheckAgain={booking.reload}
            onSignedOut={refresh}
          />
          <Ledger detail={booking.data} />
          <Cancel detail={booking.data} onDone={booking.reload} onSignedOut={refresh} />
          <Refund detail={booking.data} onDone={booking.reload} onSignedOut={refresh} />
        </>
      )}
    </Screen>
  )
}

function Stay({ detail }: { detail: Detail }) {
  const { stay } = detail

  return (
    <Section title="The stay">
      <Card tone={stay.chargeFailed ? 'alarm' : 'plain'}>
        <p className="text-sm">
          {formatStay(stay.checkin, stay.checkout)}
          <br />
          <span className="text-neutral-600">
            {stay.nights} {stay.nights === 1 ? 'night' : 'nights'} · {stay.guests}{' '}
            {stay.guests === 1 ? 'guest' : 'guests'}
          </span>
        </p>

        {detail.rooms.map((room) => (
          <p key={room.slug} className="text-sm">
            <span className="font-medium">{room.name}</span>
            {room.view && <span className="text-neutral-600"> · {room.view}</span>}
          </p>
        ))}

        <div className="flex flex-col gap-1 text-sm">
          <a href={`mailto:${stay.guestEmail}`} className="underline">
            {stay.guestEmail}
          </a>
          {stay.guestPhone && (
            <a href={`tel:${stay.guestPhone}`} className="underline">
              {stay.guestPhone}
            </a>
          )}
          {stay.guestId && (
            <Link to={`/admin/guests/${stay.guestId}`} className="underline">
              Their history and notes →
            </Link>
          )}
        </div>

        {detail.holdExpiresAt && (
          <Aside>
            This is a hold, not a booking. It reserves the room until{' '}
            {formatInstant(detail.holdExpiresAt)} while the guest finishes paying. If they do not, the
            room goes back on sale by itself.
          </Aside>
        )}

        {stay.chargeFailed && (
          <p className="text-sm font-medium text-red-900">
            The balance charge was refused on {formatInstant(stay.chargeFailed)}. The stay is still
            confirmed and the guest has been emailed. Ring them, or collect it below.
          </p>
        )}
      </Card>
    </Section>
  )
}

/**
 * The quote as it was fixed when the guest booked.
 *
 * Nothing here is recomputed. A season edited since then cannot change what this
 * says, which is the whole reason booking_rooms carries its own nightly prices —
 * so this page, the email and the PDF cannot disagree.
 */
function Quote({ detail }: { detail: Detail }) {
  const { quote, stay } = detail
  const refunded = detail.payments
    .filter((p) => p.kind === 'refund' && p.status === 'succeeded')
    .reduce((sum, p) => sum + p.amountCents, 0)

  return (
    <Section
      title="What it costs"
      note="The prices on the day it was booked. Changing the rates since does not change them."
    >
      <Card>
        <Line label={`Room, ${quote.nights} ${quote.nights === 1 ? 'night' : 'nights'}`} cents={quote.roomSubtotalCents} />
        <Line label={`NH Meals & Rooms tax (${quote.taxRatePercent}%)`} cents={quote.taxCents} />
        <Line label="Total" cents={quote.totalCents} strong />

        <hr className="border-neutral-200" />

        <Line label="Deposit" cents={quote.depositCents} />
        <Line label="Balance" cents={quote.balanceCents} />
        <Line label="Paid" cents={stay.paidCents} strong />
        {/* What was paid never goes down when money is returned, so the
            refunds are counted beside it rather than taken off it. */}
        {refunded > 0 && <Line label="Given back" cents={refunded} />}
        {stay.outstandingCents > 0 && stay.status === 'confirmed' && (
          <Line label="Still to pay" cents={stay.outstandingCents} strong />
        )}

        <p className="text-sm text-neutral-600">{chargeNote(detail)}</p>
      </Card>
    </Section>
  )
}

/**
 * One sentence on what happens to the money next, for each state a stay can be
 * in. It used to talk about the saved card on a hold nobody had paid for, and
 * about a stay "settled outside the system" while it still owed hundreds.
 */
function chargeNote({ stay }: Detail): string {
  if (stay.status === 'cancelled' || stay.status === 'expired') {
    return 'This stay is not going ahead, so nothing more will be charged.'
  }
  if (stay.status === 'pending') {
    return 'Nothing has been paid yet. The guest is still at the payment page.'
  }
  if (stay.outstandingCents <= 0) return 'Paid in full.'
  if (stay.chargeFailed) {
    return stay.balanceChargeOn
      ? `Their card was refused for the balance due on ${formatDay(stay.balanceChargeOn)}.`
      : 'Their card was refused for the balance.'
  }
  if (stay.balanceChargeOn) {
    return `The balance comes off their card on ${formatDay(stay.balanceChargeOn)} at noon.`
  }
  return 'Nothing will be charged by itself. Collect it below.'
}

function Line({ label, cents, strong }: { label: string; cents: number; strong?: boolean }) {
  return (
    <div className={`flex justify-between text-sm ${strong ? 'font-medium' : 'text-neutral-600'}`}>
      <span>{label}</span>
      <span>
        <Money cents={cents} />
      </span>
    </div>
  )
}

/**
 * Getting the money in on a stay that still owes some.
 *
 * Only shown when there is something outstanding and nothing still scheduled
 * to collect it: a booking taken over the telephone, or a website booking whose
 * T-7 charge was refused and will not be tried again. A website booking whose
 * charge is still to come needs no button, and offering one would be how a
 * guest ends up paying twice.
 */
function Collecting({
  detail,
  cardTaken,
  onCheckAgain,
  onSignedOut,
}: {
  detail: Detail
  cardTaken: CardTaken | null
  onCheckAgain: () => void
  onSignedOut: () => void
}) {
  const { stay } = detail
  const [working, setWorking] = useState(false)
  const [sent, setSent] = useState(false)
  const [error, setError] = useState<Error | null>(null)

  // The server decides (stay.Collectable); the screen only shows the answer.
  const collectable = detail.collectable

  if (cardTaken && (cardTaken.recorded || !collectable)) {
    return (
      <Saved>
        <Money cents={cardTaken.cardTakenCents} /> taken on the card and recorded against the
        booking.
      </Saved>
    )
  }

  if (!collectable) return null

  // The card went through but Stripe has not yet told the inn, so the money
  // still reads as outstanding. Offering to take it again here is how a guest
  // gets charged twice.
  if (cardTaken) {
    return (
      <Section title="Collecting what is owed">
        <Card>
          <p className="text-sm">
            <Money cents={cardTaken.cardTakenCents} /> was taken on the card. Stripe has not
            confirmed it to the inn yet, so it still shows as outstanding; it normally arrives
            within a few minutes. Do not take it again.
          </p>
          <div>
            <Button onClick={onCheckAgain}>Check again</Button>
          </div>
        </Card>
      </Section>
    )
  }

  async function send() {
    setWorking(true)
    setError(null)
    try {
      await requestPayment(stay.code)
      setSent(true)
    } catch (err) {
      report(err, onSignedOut, setError)
      // Paid, or cancelled, since this screen was read: show what is true now.
      if (refused(err)) onCheckAgain()
    } finally {
      setWorking(false)
    }
  }

  return (
    <Section
      title="Collecting what is owed"
      note={
        stay.chargeFailed
          ? 'The card on file was refused and will not be tried again, so it is settled by hand.'
          : 'Nothing is scheduled against a card for this booking, so it is settled by hand.'
      }
    >
      <Card>
        <p className="text-sm">
          <Money cents={stay.outstandingCents} /> still to pay.
        </p>

        {error && <ErrorNote error={error} />}
        {sent && (
          <p className="text-sm text-emerald-900">
            Sent to {stay.guestEmail}. They can pay it whenever; the room is theirs either way,
            and nothing expires.
          </p>
        )}

        <div className="flex flex-wrap gap-2">
          <ButtonLink to={`/admin/bookings/${stay.code}/collect`} kind="primary">
            Take a card now
          </ButtonLink>
          <Button onClick={send} disabled={working}>
            {working ? 'Sending…' : sent ? 'Send it again' : 'Email them a link'}
          </Button>
        </div>
      </Card>
    </Section>
  )
}

/**
 * The ledger.
 *
 * Refunds are their own rows rather than reductions (decision #25): what was
 * collected only ever grows. A history that quietly netted out could not answer
 * "what did we actually charge this card", which is the question a dispute asks.
 */
function Ledger({ detail }: { detail: Detail }) {
  return (
    <Section title="Payments">
      {detail.payments.length === 0 ? (
        <Empty>Nothing has been charged against this booking.</Empty>
      ) : (
        detail.payments.map((payment, i) => (
          <Card key={`${payment.stripeId}:${payment.status}:${i}`}>
            <div className="flex justify-between text-sm">
              <span className="font-medium">
                {paymentWords[payment.kind] ?? payment.kind}
                {payment.status === 'failed' && (
                  <span className="ml-2 rounded-full bg-red-100 px-2 py-0.5 text-xs font-medium text-red-900">
                    Refused
                  </span>
                )}
              </span>
              <span className={payment.status === 'failed' ? 'text-neutral-500 line-through' : ''}>
                {payment.kind === 'refund' && '−'}
                <Money cents={payment.amountCents} />
              </span>
            </div>
            {/* The card processor's reference stays, small, for the day a
                charge is disputed and the bank asks which one. */}
            <p className="text-xs break-all text-neutral-500">
              {formatInstant(payment.at)} · Stripe reference {payment.stripeId}
            </p>
          </Card>
        ))
      )}
    </Section>
  )
}

// The ledger's own words for each kind of payment, which read as code.
const paymentWords: Record<string, string> = {
  deposit: 'Deposit',
  full: 'Paid in full',
  balance: 'Balance',
  refund: 'Given back',
}

/**
 * Quote before button, on the owner's side too.
 *
 * The figure shown is the same `payments.RefundFor` the guest's own manage page
 * quotes, against the same civil day — so an owner and a guest looking at the
 * same booking on the same day see the same number, which is the property that
 * matters when one of them is on the phone to the other.
 */
function Cancel({
  detail,
  onDone,
  onSignedOut,
}: {
  detail: Detail
  onDone: () => void
  onSignedOut: () => void
}) {
  const [confirming, setConfirming] = useState(false)
  const [working, setWorking] = useState(false)
  const [error, setError] = useState<Error | null>(null)
  const { root, press } = useConfirmFocus(confirming)
  // What went back, once this page has cancelled the stay. Without it the
  // section just vanished and the badge at the top changed, and the owner was
  // left to work out whether the refund and the guest's email had gone
  // (WALK-5).
  const [done, setDone] = useState<number | null>(null)

  async function submit() {
    setWorking(true)
    setError(null)
    try {
      await cancelStay(detail.stay.code, detail.refund?.refundCents)
      setDone(detail.refund?.refundCents ?? 0)
      onDone()
    } catch (err) {
      report(err, onSignedOut, setError)
      // Refused because the figure above went out of date (the clock crossed
      // into the last seven days, or a refund went meanwhile), or because the
      // stay was cancelled from elsewhere: the server's sentence says to
      // reload, so the screen does, and the figure beside the button is the
      // one a second press would get. The note stays where it is (P7-WEB-4).
      if (!(err instanceof ApiError && err.status === 401)) onDone()
    } finally {
      setWorking(false)
      // Back to the button that asked, which a failure leaves under its note.
      press()
      setConfirming(false)
    }
  }

  if (done !== null) {
    return (
      <Section title="Cancelling">
        <Saved>
          Cancelled. The room is back on sale
          {done > 0 ? (
            <>
              , <Money cents={done} /> is on its way back to the guest
            </>
          ) : null}
          , and the guest has been emailed.
        </Saved>
      </Section>
    )
  }

  // A stay that is already over has its badge at the top of the page; a
  // section saying "only a confirmed stay can be cancelled" under it was
  // noise. A hold lets go of the room by itself.
  if (!detail.cancellable && detail.stay.status !== 'confirmed') return null

  if (!detail.cancellable) {
    return (
      <Section title="Cancelling">
        <Aside>{detail.reason ?? 'This stay cannot be cancelled.'}</Aside>
      </Section>
    )
  }

  const refund = detail.refund

  return (
    <Section title="Cancelling">
      <Card>
        {refund && refund.paidCents === 0 && (
          <p className="text-sm text-neutral-600">
            Nothing has been paid, so there is nothing to give back.
          </p>
        )}
        {refund && refund.paidCents > 0 && (
          <div className="flex flex-col gap-1">
            <Line label="Paid" cents={refund.paidCents} />
            {refund.alreadyRefundedCents > 0 && (
              <Line label="Already refunded" cents={refund.alreadyRefundedCents} />
            )}
            <Line label="The inn keeps" cents={refund.retainedCents} />
            <Line label="Back to the guest" cents={refund.refundCents} strong />
            <p className="text-sm text-neutral-600">
              {refund.late
                ? 'Inside seven days, so the deposit is forfeit.'
                : 'More than seven days out, so everything comes back less the card processor’s cut.'}
            </p>
          </div>
        )}

        {error && <ErrorNote error={error} />}

        <div ref={root} className="flex flex-col">
          {confirming ? (
            <div className="flex flex-col gap-2 sm:flex-row">
              <Button kind="danger" onClick={submit} disabled={working}>
                {working ? 'Cancelling…' : 'Yes, cancel this stay'}
              </Button>
              <Button
                onClick={() => {
                  press()
                  setConfirming(false)
                }}
                disabled={working}
              >
                Keep the booking
              </Button>
            </div>
          ) : (
            <Button
              kind="danger"
              onClick={() => {
                press()
                setConfirming(true)
              }}
            >
              Cancel this stay
            </Button>
          )}
        </div>

        {confirming && (
          <p className="text-sm text-neutral-600">
            This puts the room back on sale, queues the refund and emails the guest, all together,
            so none of them can happen without the others.
          </p>
        )}
      </Card>
    </Section>
  )
}

/**
 * A refund without a cancellation: the no-show, the cut-short visit, the
 * goodwill gesture. The cases decision #9's arithmetic has no branch for.
 *
 * No step-up authentication (decision #15) — it is the owners' call and the
 * phone is locked. The amount is typed rather than defaulted, because an empty
 * box meaning "everything" is the difference between a gesture and a whole
 * stay's money.
 */
function Refund({
  detail,
  onDone,
  onSignedOut,
}: {
  detail: Detail
  onDone: () => void
  onSignedOut: () => void
}) {
  const [amount, setAmount] = useState('')
  const [working, setWorking] = useState(false)
  const [error, setError] = useState<Error | null>(null)
  const [sent, setSent] = useState<number | null>(null)

  // The name of the refund being confirmed, picked when the owner says how
  // much and kept until it is sent. Pressing "Yes" again after an answer that
  // never arrived sends the same name, and the server takes the second arrival
  // as the refund it already has rather than sending the money twice.
  const [requestId, setRequestId] = useState<string | null>(null)
  const { root, press } = useConfirmFocus(requestId !== null)

  // A refusal stays readable when the reload it causes finds nothing left.
  if (detail.refundableCents <= 0 && sent === null && !error) return null

  const cents = inputToCents(amount)
  const tooMuch = cents > detail.refundableCents

  function edit(value: string) {
    setAmount(value)
    setRequestId(null)
    setError(null)
  }

  async function submit() {
    if (!requestId) return
    setWorking(true)
    setError(null)
    try {
      await refundStay(detail.stay.code, cents, requestId, detail.refundableCents)
      setSent(cents)
      setAmount('')
      setRequestId(null)
      onDone()
    } catch (err) {
      report(err, onSignedOut, setError)
      // Refused, usually because what is left has moved since this screen was
      // read (the other phone sent a refund), so the screen reads it again and
      // the next press is a new request at the figure it shows. After a lost
      // answer nothing changes: the same name has to go again, or the money
      // could go twice.
      if (refused(err)) {
        press()
        setRequestId(null)
        onDone()
      }
    } finally {
      setWorking(false)
    }
  }

  return (
    <Section
      title={detail.stay.status === 'confirmed' ? 'Refund without cancelling' : 'Give money back'}
      note="For a no-show, a shortened stay or a goodwill gesture: anything the cancellation policy does not cover."
    >
      <Card>
        {sent !== null && (
          <p className="text-sm text-emerald-900">
            <Money cents={sent} /> queued to go back to the guest. It goes back against the payments
            that collected it, and is tried again by itself if the card processor is down. The
            guest gets an email once it has gone.
          </p>
        )}

        <Field
          label="How much?"
          hint={
            <>
              At most <Money cents={detail.refundableCents} />: what has been paid, less what has
              already gone back.
            </>
          }
        >
          <Input
            lead="$"
            inputMode="decimal"
            value={amount}
            onChange={(e) => edit(e.target.value)}
            placeholder="0.00"
            disabled={working}
          />
        </Field>

        {tooMuch && (
          <p className="text-sm text-red-900">
            That is more than the <Money cents={detail.refundableCents} /> left to refund.
          </p>
        )}

        {/* Beside the buttons rather than at the top of the card, which on a
            phone is a screen away from where the owner just tapped. */}
        {error && <ErrorNote error={error} />}

        <div ref={root} className="flex flex-col gap-3">
          {requestId ? (
            <>
              <p className="text-sm font-medium">
                Send <Money cents={cents} /> back to {detail.stay.guestName || 'the guest'}? Money
                that has gone back cannot be taken again.
              </p>
              <div className="flex flex-col gap-2 sm:flex-row">
                <Button kind="danger" onClick={submit} disabled={working}>
                  {working ? 'Sending…' : error ? 'Try again' : 'Yes, send it back'}
                </Button>
                <Button
                  onClick={() => {
                    press()
                    edit(amount)
                  }}
                  disabled={working}
                >
                  Not now
                </Button>
              </div>
            </>
          ) : (
            <Button
              kind="danger"
              onClick={() => {
                press()
                setSent(null)
                setError(null)
                setRequestId(newRequestId())
              }}
              disabled={cents <= 0 || tooMuch}
            >
              Send this back
            </Button>
          )}
        </div>
      </Card>
    </Section>
  )
}

/**
 * A name for one refund, random enough that two can never share one.
 *
 * getRandomValues rather than randomUUID, which a browser offers only on a
 * secure page: the console is served over HTTPS, but a laptop reaching a
 * development server by its address on the network is not.
 */
function newRequestId(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
}
