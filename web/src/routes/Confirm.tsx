import { useState } from 'react'
import { Link, useNavigate, useParams, useSearchParams } from 'react-router'

import { ErrorNote, Layout, Loading } from '../components/Layout'
import { PriceBreakdown } from '../components/PriceBreakdown'
import { Field as SharedField } from '../components/Field'
import { buttonPrimary, fieldInput, inlineLink, reference } from '../components/ui'
import { ApiError, createBooking, fetchRoom, type RoomDetail } from '../lib/api'
import { pressAnswered, pressFor, roomPressedFor } from '../lib/holdRequest'
import { rememberPayToken } from '../lib/payToken'
import { session } from '../lib/storage'
import { formatLong } from '../lib/dates'
import { parseStay, staySearch } from '../lib/stay'
import type { Stay } from '../lib/api'
import { useAsync } from '../lib/useAsync'

/**
 * The confirm screen: what you are booking, what it costs, and who you are.
 *
 * No payment. The submit button creates a booking and a hold on the room
 * (build-order step 3); collecting money is step 4, and none of this needs a
 * Stripe account to work.
 */
export function Confirm() {
  const { slug = '' } = useParams()
  const [params] = useSearchParams()
  const stay = parseStay(params)
  const room = useAsync(() => fetchRoom(slug, stay ?? undefined), [
    slug,
    stay?.checkin,
    stay?.checkout,
    stay?.guests,
  ])

  return (
    <Layout title="Confirm your stay">
      {!stay && (
        <div className="flex flex-col gap-4">
          <p className="text-neutral-600">Those dates are incomplete. Start from the search.</p>
          <CheckDates />
        </div>
      )}
      {/* Not while asking again: the form stays, with what the guest typed. */}
      {stay && room.loading && !room.data && <Loading what="your stay" />}
      {stay && room.error && (
        <div className="flex flex-col gap-4">
          <ErrorNote error={room.error} onAgain={room.reload} />
          {/* A bookmark or a shared link whose dates have passed: asking again
              gets the same answer, and other dates are the way on. */}
          {room.error instanceof ApiError && room.error.status === 400 && <CheckDates />}
        </div>
      )}
      {stay && room.data && (
        <ConfirmForm
          // A press whose answer was lost may be what holds the room now. The
          // form stays, as it was, so that pressing again can find out.
          room={(!room.data.available && roomPressedFor(room.data.slug, stay)) || room.data}
          stay={stay}
          // Asked again when holding the room was refused because what this
          // page shows has gone out of date.
          onStale={room.reload}
        />
      )}
    </Layout>
  )
}

function CheckDates() {
  return (
    <Link to="/" className={`w-fit ${buttonPrimary}`}>
      Check dates
    </Link>
  )
}

/**
 * Remembers, for this tab, which booking holds a room for a stay.
 *
 * A hold takes the room off sale — to the guest who made it as much as to
 * anybody — so pressing back from the hold page to correct an email address
 * used to land on "That room is no longer available", about the guest's own
 * hold, with a link to look for another room (SWEEPWEB-6). With this the page
 * can say whose hold it is and send them back to it. Session storage, so it is
 * this tab's and is gone with it; storage that refuses (some private modes)
 * only costs the note.
 */
function holdKey(slug: string, stay: Stay): string {
  return `bh-hold:${slug}:${stay.checkin}:${stay.checkout}`
}

function rememberHold(slug: string, stay: Stay, code: string) {
  session.set(holdKey(slug, stay), code)
}

function heldHere(slug: string, stay: Stay): string | null {
  return session.get(holdKey(slug, stay))
}

function ConfirmForm({
  room,
  stay,
  onStale,
}: {
  room: RoomDetail
  stay: Stay
  /** Holding was refused because the room or its price moved: ask again. */
  onStale: () => void
}) {
  const navigate = useNavigate()

  const [name, setName] = useState('')
  const [email, setEmail] = useState('')
  const [phone, setPhone] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [submitting, setSubmitting] = useState(false)
  const [agreed, setAgreed] = useState(false)

  const ours = room.available ? null : heldHere(room.slug, stay)
  if (ours) {
    return (
      <div className="flex flex-col gap-3">
        {/* Started, not held: the hold may since have run out or been paid
            for, and the booking's own page is what says which. */}
        <h1 className="text-2xl font-semibold tracking-tight">
          You have already started a booking for this room
        </h1>
        <p className="text-neutral-600">
          {room.name} for {formatLong(stay.checkin)} to {formatLong(stay.checkout)} is under
          booking reference <span className={reference}>{ours}</span>. Your booking
          shows where it stands and how to pay for it.
        </p>
        <Link
          to={`/bookings/${ours}`}
          className={`self-start ${buttonPrimary}`}
        >
          Go to your booking
        </Link>
      </div>
    )
  }

  if (!room.available) {
    return (
      <div className="flex flex-col gap-3">
        <h1 className="text-2xl font-semibold tracking-tight">That room is no longer available</h1>
        <p className="text-neutral-600">
          {room.name} cannot be booked for {formatLong(stay.checkin)} to{' '}
          {formatLong(stay.checkout)}.
        </p>
        {/* A button: it is the one way on from here (WALK-3). */}
        <Link
          to={`/search?${staySearch(stay)}`}
          className={`self-start ${buttonPrimary}`}
        >
          See what else is free
        </Link>
      </div>
    )
  }

  async function submit(event: React.FormEvent) {
    event.preventDefault()
    setError(null)
    setSubmitting(true)

    try {
      const booking = await createBooking(pressFor(room, stay), {
        roomSlug: room.slug,
        checkin: stay.checkin,
        checkout: stay.checkout,
        guests: stay.guests,
        // The total the guest is looking at. The server prices the stay itself
        // and rejects the booking if the two disagree, so nobody is charged a
        // number they were never shown.
        expectedTotalCents: room.quote.totalCents,
        guest: { name, email, phone },
        // The tick-box above. The server refuses the booking without it and
        // stamps its own clock on the record, so this says "agreed now" and
        // nothing about when.
        acceptedPolicies: agreed,
      })
      rememberHold(room.slug, stay, booking.code)
      rememberPayToken(booking.code, booking.payToken)
      pressAnswered(room.slug, stay)
      navigate(`/bookings/${booking.code}`)
    } catch (e) {
      setError(e instanceof Error ? e.message : 'The booking could not be completed.')
      setSubmitting(false)
      // A 409 is the room taken or the price moved since this page loaded. The
      // server says so; asking it again puts the new total, or "no longer
      // available", on the page in place of the old one. Before, the old total
      // stayed and every further press was refused the same way (SWEEPWEB-3).
      if (e instanceof ApiError && e.status === 409) {
        pressAnswered(room.slug, stay)
        onStale()
      }
    }
  }

  return (
    <div className="flex flex-col gap-8">
      <h1 className="text-2xl font-semibold tracking-tight">Confirm your stay</h1>

      {/* Side by side from lg. Below that the summary reads first and the form
          follows it, which is the order somebody fills them in anyway. */}
      <div className="grid grid-cols-1 gap-8 lg:grid-cols-2">
        <section className="flex flex-col gap-4 rounded-lg border border-sienna-line bg-sienna p-4">
          <div>
            <h2 className="font-medium">{room.name}</h2>
            <p className="text-sm text-neutral-600">
              {formatLong(stay.checkin)} → {formatLong(stay.checkout)}
            </p>
            <p className="text-sm text-neutral-600">
              {stay.guests} {stay.guests === 1 ? 'guest' : 'guests'}
            </p>
          </div>

          {/* What is taken today and when the rest follows, before the box
              that agrees to the deposit terms rather than only after the
              room is held (WALK-1). The same panel the hold page shows. */}
          <PriceBreakdown
            quote={room.quote}
            nightlyCents={room.nightlyCents}
            checkin={stay.checkin}
            payment={
              room.chargeNowCents
                ? {
                    status: 'pending',
                    chargeNowCents: room.chargeNowCents,
                    balanceChargeOn: room.balanceChargeOn,
                    paidCents: 0,
                    outstandingCents: room.quote.totalCents,
                  }
                : undefined
            }
          />
        </section>

        <form className="flex flex-col gap-4" onSubmit={submit}>
          <Field label="Name" value={name} onChange={setName} autoComplete="name" required />
          <Field
            label="Email"
            value={email}
            onChange={setEmail}
            type="email"
            autoComplete="email"
            required
            hint="Your confirmation goes here."
          />
          <Field
            label="Phone"
            value={phone}
            onChange={setPhone}
            type="tel"
            autoComplete="tel"
            required
            hint="In case we need to reach you about your arrival."
          />

          {/*
            The policies have to be accepted before the room can be held.

            `required` on the input is what enforces it — the browser's own
            validation, so the form cannot be submitted by pressing return in a
            text field either, which is what a disabled button alone would miss.

            The link opens in a new tab on purpose: sending somebody away from a
            half-filled booking form to read the terms, and losing what they had
            typed, is how a booking becomes an abandoned one.
          */}
          <label className="flex items-start gap-3 rounded-lg border border-sienna-line bg-sienna p-4 text-sm">
            <input
              type="checkbox"
              required
              checked={agreed}
              onChange={(e) => setAgreed(e.target.checked)}
              className="mt-0.5 size-4 shrink-0"
            />
            <span className="text-neutral-700">
              I have read and agree to{' '}
              <Link
                to="/policies"
                target="_blank"
                rel="noopener noreferrer"
                className={inlineLink}
              >
                The Beal House policies
              </Link>
              , including the deposit and cancellation terms.
            </span>
          </label>

          {/*
            Not a second checkbox. What happens to the details typed above is
            information offered at the moment they are typed; agreement is what
            the box is for.
          */}
          <p className="text-xs text-neutral-500">
            How we look after your details, and how to have them deleted, is under{' '}
            <Link
              to="/policies#privacy"
              target="_blank"
              rel="noopener noreferrer"
              className={inlineLink}
            >
              Your details
            </Link>{' '}
            in the policies.
          </p>

          {error && <ErrorNote error={new Error(error)} />}

          <button
            type="submit"
            disabled={submitting || !agreed}
            className={buttonPrimary}
          >
            {submitting ? 'Holding the room…' : 'Hold this room'}
          </button>

          <p className="text-xs text-neutral-500">
            Nothing is charged yet. We hold the room for you while you finish.
          </p>
        </form>
      </div>
    </div>
  )
}

type FieldProps = {
  label: string
  value: string
  onChange: (value: string) => void
  type?: string
  autoComplete?: string
  required?: boolean
  hint?: string
}

function Field({ label, value, onChange, type = 'text', autoComplete, required, hint }: FieldProps) {
  return (
    <SharedField label={label} hint={hint} optional={!required}>
      <input
        className={fieldInput}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        type={type}
        autoComplete={autoComplete}
        required={required}
      />
    </SharedField>
  )
}
