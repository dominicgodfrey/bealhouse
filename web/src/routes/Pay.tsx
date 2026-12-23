import { Elements, PaymentElement, useElements, useStripe } from '@stripe/react-stripe-js'
import { useEffect, useState } from 'react'
import { Link, Navigate, useNavigate, useParams, useSearchParams } from 'react-router'

import { CardFormDidNotLoad } from '../components/CardFormDidNotLoad'
import { ErrorNote, ErrorPage, Layout, Loading } from '../components/Layout'
import { buttonPrimary, quietLink, reference } from '../components/ui'
import {
  ApiError,
  devPay,
  fetchBooking,
  openPayment,
  serverNow,
  type Booking,
  type PaymentIntent,
} from '../lib/api'
import { formatInnTime } from '../lib/dates'
import { recallPayToken, rememberPayToken } from '../lib/payToken'
import { alreadyTaken, stripeFor } from '../lib/stripe'
import { formatCents } from '../lib/money'
import { useAsync } from '../lib/useAsync'

/**
 * The pay page.
 *
 * Opening the payment is a POST with no body: the amount is the server's to
 * derive from the booking, and this page only learns it in order to show the
 * guest the figure their card will see.
 *
 * Nothing here confirms anything. The card form hands off to Stripe, Stripe
 * calls the webhook, and the webhook is what turns a hold into a stay — so a
 * guest who pays and closes the tab is still booked.
 */
export function Pay() {
  const { code = '' } = useParams()
  const token = usePayToken(code)
  // The booking alongside the payment, in parallel, for the one thing the
  // payment does not carry: when the hold runs out. Only that line depends on
  // it, so failing to read it costs the line and not the card form.
  const page = useAsync(
    () => Promise.all([openPayment(code, token), fetchBooking(code).catch(() => null)]),
    [code, token],
  )

  // Paying leaves this page for the bank or the booking, and Back can return it
  // exactly as it was left: "Processing payment…" on a button that never comes
  // back, with the hold running, or over a payment that has gone through. So it
  // is opened again, and the server says whether there is anything to pay.
  const { reload } = page
  useEffect(() => {
    const returned = (event: PageTransitionEvent) => {
      if (event.persisted) reload()
    }
    window.addEventListener('pageshow', returned)
    return () => window.removeEventListener('pageshow', returned)
    // Whichever render's `reload` this is, it does the same.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  if (page.loading) return <Layout title="Payment"><Loading what="the payment form" /></Layout>
  // A 409 is a booking that exists and cannot be paid now: already paid,
  // cancelled, or a hold that has run out. It is mostly met by pressing back
  // from the bank, reloading after paying, or an old emailed pay link. The
  // booking's own page says which in the guest's terms, so they go straight
  // there. Before, it was a red error: "already been paid", good news, read as
  // a failure, and a cancelled stay was told its hold "may have run out"
  // (WALK-11).
  if (page.error instanceof ApiError && page.error.status === 409) {
    return <Navigate to={`/bookings/${code}`} replace />
  }
  if (page.error) {
    // A 403 is a payment link that has expired, or this page opened in a
    // browser that did not make the hold. Anything else may pass, and the hold
    // is running meanwhile. Either way the booking's own page says where the
    // stay stands, so the guest is not left on a sentence with nowhere to go,
    // or led away from a room they are holding.
    return (
      <Layout title="Payment">
        <ErrorPage heading="Payment" error={page.error} onAgain={page.reload}>
          <Link to={`/bookings/${code}`} className={`self-start ${quietLink}`}>
            See your booking
          </Link>
        </ErrorPage>
      </Layout>
    )
  }
  if (!page.data) return null

  const [payment, booking] = page.data

  return (
    <Layout title="Payment">
      <div className="flex max-w-xl flex-col gap-6">
        <header className="flex flex-col gap-1">
          <h1 className="text-2xl font-semibold tracking-tight">Payment</h1>
          <p className="text-sm text-neutral-600">
            Booking reference <span className={reference}>{code}</span> ·{' '}
            <span className="font-medium text-neutral-900">
              {formatCents(payment.amountCents)}
            </span>{' '}
            due now
          </p>
        </header>

        {booking && <HeldUntil booking={booking} />}

        {payment.devPayment ? (
          <StandInPayment code={code} />
        ) : (
          <CardPayment code={code} payment={payment} />
        )}
      </div>
    </Layout>
  )
}

/**
 * The payment token this page opens the payment with (lib/payToken.ts).
 *
 * From the address when the guest followed an emailed payment link, and then
 * kept and taken out of the address: it should not sit in the browser's history
 * or ride along on a screenshot, and a guest who comes back from their bank to
 * the hold page and presses pay again still has it. Otherwise it is the one the
 * hold left behind in this browser.
 */
function usePayToken(code: string): string | null {
  const [params, setParams] = useSearchParams()
  const fromLink = params.get('t')
  const [token] = useState(() => fromLink ?? recallPayToken(code))

  useEffect(() => {
    if (!fromLink) return
    rememberPayToken(code, fromLink)
    const rest = new URLSearchParams(params)
    rest.delete('t')
    setParams(rest, { replace: true })
  }, [code, fromLink, params, setParams])

  return token
}

/**
 * When the hold runs out, as a time at the inn and not a countdown.
 *
 * A ticking clock beside a card form hurries a guest who is typing a card
 * number, which is the moment not to. A plain time says the same thing and
 * leaves them to it. Only a hold has one: a balance paid from an emailed link
 * is for a stay already confirmed, and shows nothing here.
 *
 * A hold already gone gets the hold page's own words. The room may well still
 * be free, and payable (decision #24); reloading is how to find out, because
 * opening the payment again checks.
 */
function HeldUntil({ booking }: { booking: Booking }) {
  if (booking.status !== 'pending') return null

  const expires = booking.holdExpiresAt
  // The server's clock, which set the expiry, as the hold page counts it: on a
  // device running fast, Date.now() said the hold had run out beside a card
  // form that would still have paid for it (P3-DATES-2, SWEEPWEB-5).
  if (!expires || new Date(expires).getTime() <= serverNow()) {
    return (
      <p className="rounded-lg border border-amber-200 bg-amber-50 px-4 py-3 text-sm text-amber-900">
        Your hold has run out and the room is back on sale. If nobody else has taken it, you can
        still pay for it here.
      </p>
    )
  }

  return (
    <p className="rounded-lg border border-sienna-line bg-sienna px-4 py-3 text-sm">
      We are holding this room for you until{' '}
      <span className="font-medium">{formatInnTime(expires)}</span>.
    </p>
  )
}

function CardPayment({ code, payment }: { code: string; payment: PaymentIntent }) {
  if (!payment.publishableKey) {
    return (
      <p className="rounded-lg border border-amber-200 bg-amber-50 px-4 py-3 text-sm text-amber-900">
        The card form cannot load: this server has a payment processor configured but no
        publishable key to identify it with. Nothing has been charged.
      </p>
    )
  }

  return <CardElements code={code} payment={payment} />
}

function CardElements({ code, payment }: { code: string; payment: PaymentIntent }) {
  // One promise for the life of the page: `<Elements>` takes its stripe prop
  // once and warns if it changes.
  const [stripe] = useState(() => stripeFor(payment.publishableKey))
  const [failed, setFailed] = useState(false)
  const navigate = useNavigate()

  // The booking's own page, as Stripe's own redirect opens it: it waits for
  // the webhook and has the words for a payment that has gone through.
  const paid = () => navigate(`/bookings/${code}?redirect_status=succeeded`, { replace: true })

  // Also what the form does with a payment that is already finished.
  async function loadError() {
    const loaded = await stripe
    if (loaded && (await alreadyTaken(loaded, payment.clientSecret))) paid()
    else setFailed(true)
  }

  useEffect(() => {
    let live = true
    stripe.then((loaded) => live && !loaded && setFailed(true))
    return () => {
      live = false
    }
  }, [stripe])

  if (failed) return <CardFormDidNotLoad />

  return (
    <Elements stripe={stripe} options={{ clientSecret: payment.clientSecret }}>
      <CardForm
        code={code}
        clientSecret={payment.clientSecret}
        onLoadError={loadError}
        onPaid={paid}
      />
    </Elements>
  )
}

function CardForm({
  code,
  clientSecret,
  onLoadError,
  onPaid,
}: {
  code: string
  clientSecret: string
  onLoadError: () => void
  /** The card had already been charged for this when the form said otherwise. */
  onPaid: () => void
}) {
  const stripe = useStripe()
  const elements = useElements()
  const [error, setError] = useState<string | null>(null)
  const [submitting, setSubmitting] = useState(false)

  async function submit(event: React.FormEvent) {
    event.preventDefault()
    if (!stripe || !elements) return

    setSubmitting(true)
    setError(null)

    // On success the browser leaves for the card's bank and comes back to
    // return_url. Nothing after this line runs in that case, which is exactly
    // why the webhook — not this page — is what confirms the booking.
    try {
      const result = await stripe.confirmPayment({
        elements,
        confirmParams: { return_url: `${window.location.origin}/bookings/${code}` },
      })

      // Only reached when the payment failed before leaving: a declined card, a
      // form that did not validate. Stripe's own message is the useful one,
      // unless what it refused was paying twice.
      if (await alreadyTaken(stripe, clientSecret, result.error)) return onPaid()
      setError(result.error.message ?? 'That payment could not be completed.')
    } catch {
      // Thrown rather than returned when the request to Stripe never got
      // there. Left uncaught, the button stayed on "Working…" for good.
      if (await alreadyTaken(stripe, clientSecret)) return onPaid()
      setError(
        "We could not reach the card processor. Check your connection and try again; " +
          'if your card was charged, your confirmation email will say so.',
      )
    }
    setSubmitting(false)
  }

  return (
    <form onSubmit={submit} className="flex flex-col gap-4">
      {/* Stripe's form shows its own outline while it fills in, but only once
          its script is here. Until then, on a slow connection, there was a dead
          button under an empty space, with the hold running. */}
      {!stripe && <Loading what="the payment form" />}
      <PaymentElement onLoadError={onLoadError} />

      {/* An alert, like every other error on the site: a declined card is the
          one a guest most needs to hear about. */}
      {error && <ErrorNote error={new Error(error)} />}

      <button
        type="submit"
        disabled={!stripe || submitting}
        className={buttonPrimary}
      >
        {submitting ? 'Processing payment…' : 'Pay and confirm'}
      </button>

      <p className="text-xs text-neutral-500">
        Card details go straight to Stripe and never reach this server.
      </p>
    </form>
  )
}

/**
 * The stand-in for the card form when the server is running against the fake
 * processor.
 *
 * Everything past this button is real: it asks the server to deliver a properly
 * signed webhook to its own handler, which verifies the signature and runs the
 * same state machine a live payment would. Only the card is imaginary.
 */
function StandInPayment({ code }: { code: string }) {
  const navigate = useNavigate()
  const [error, setError] = useState<string | null>(null)
  const [submitting, setSubmitting] = useState(false)

  async function pretend() {
    setSubmitting(true)
    setError(null)
    try {
      await devPay(code)
      navigate(`/bookings/${code}?redirect_status=succeeded`)
    } catch (thrown) {
      setError((thrown as Error).message)
      setSubmitting(false)
    }
  }

  return (
    <div className="flex flex-col gap-4">
      <p className="rounded-lg border border-amber-300 bg-amber-50 px-4 py-3 text-sm text-amber-900">
        <strong>No payment processor is connected.</strong> This button stands in for the card
        form: it confirms the booking through the real webhook without any money moving. It
        exists only in development.
      </p>

      {error && <ErrorNote error={new Error(error)} />}

      <button
        type="button"
        onClick={pretend}
        disabled={submitting}
        className={buttonPrimary}
      >
        {submitting ? 'Working…' : 'Pretend the card was accepted'}
      </button>
    </div>
  )
}
