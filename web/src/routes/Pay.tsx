import { Elements, PaymentElement, useElements, useStripe } from '@stripe/react-stripe-js'
import { loadStripe } from '@stripe/stripe-js/pure'
// The type only: `import type` is erased at compile time, so this is not the
// side-effecting import the line above exists to avoid. /pure exports the
// function and not the types.
import type { Stripe } from '@stripe/stripe-js'
import { useEffect, useState } from 'react'
import { Link, Navigate, useNavigate, useParams, useSearchParams } from 'react-router'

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
import { formatCents } from '../lib/money'
import { useAsync } from '../lib/useAsync'

/**
 * loadStripe fetches a script and should happen once per key, not once per
 * render. Cached here rather than at module scope because the key arrives with
 * the payment rather than being baked into the build — the same bundle has to
 * work against test keys, live keys, and no keys at all.
 *
 * **The import is `/pure` and that is the load-bearing part.** Importing
 * `@stripe/stripe-js` fetches js.stripe.com as a side effect of the import
 * itself, which its own README says plainly. This app is one bundle with no
 * route splitting, so that side effect ran on every page — the home page, the
 * rooms, the restaurant — and brought Stripe's fraud beacon and its
 * m.stripe.com cookie with it. Lighthouse on the home page is what found it:
 * two Best Practices failures, both this.
 *
 * It was doing that while the inn had no Stripe account at all. Loading it
 * everywhere is Stripe's own recommendation, because browsing signal makes
 * their fraud detection better — but that is a trade to make deliberately for a
 * seven-room inn, not one to inherit from an import, and it sits badly beside
 * self-hosting the webfonts to keep a third party off the critical path.
 *
 * `/pure` moves the fetch to the first `loadStripe` call, so Stripe.js loads on
 * this page and the console's Collect screen and nowhere else. To give up the
 * remaining signal as well, `loadStripe.setLoadParameters({ advancedFraudSignals:
 * false })` — that one moves fraud liability and is not ours to take quietly.
 */
const stripeByKey = new Map<string, Promise<Stripe | null>>()

/**
 * Null when Stripe.js could not be fetched — offline, or a content blocker that
 * stops js.stripe.com — rather than a rejection. `<Elements>` waits on this
 * promise with no handler for a failure, so a rejection left the card form
 * unrendered and the pay button greyed out for good, with nothing on the page
 * to say why (SWEEPWEB-2). A failure is also forgotten, so trying again
 * fetches again rather than replaying it.
 */
function stripeFor(publishableKey: string): Promise<Stripe | null> {
  const existing = stripeByKey.get(publishableKey)
  if (existing) return existing

  const loading = loadStripe(publishableKey).catch(() => {
    stripeByKey.delete(publishableKey)
    return null
  })
  stripeByKey.set(publishableKey, loading)
  return loading
}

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
    // browser that did not make the hold. The booking's own page says where the
    // stay stands, so the guest is not left on a sentence with nowhere to go.
    const known = page.error instanceof ApiError && page.error.status === 403
    return (
      <Layout title="Payment">
        <ErrorPage heading="Payment" error={page.error}>
          {known ? (
            <Link to={`/bookings/${code}`} className={`self-start ${quietLink}`}>
              See your booking
            </Link>
          ) : (
            <Link to="/" className={`self-start ${quietLink}`}>
              Back to the inn
            </Link>
          )}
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
      <CardForm code={code} onLoadError={() => setFailed(true)} />
    </Elements>
  )
}

/**
 * The card form could not be put on the page. Nothing has been charged — the
 * form is what charges — and the hold is still running, so the useful things
 * to say are those two and how to try again.
 */
function CardFormDidNotLoad() {
  return (
    <div role="alert" className="flex flex-col gap-3 rounded-lg border border-red-200 bg-red-50 px-4 py-3 text-sm text-red-800">
      <p>
        The card form did not load, so nothing has been charged. Check your connection, and if
        your browser blocks content from other sites, allow js.stripe.com for this page.
      </p>
      <button
        type="button"
        onClick={() => window.location.reload()}
        className={`self-start ${buttonPrimary}`}
      >
        Try again
      </button>
    </div>
  )
}

function CardForm({ code, onLoadError }: { code: string; onLoadError: () => void }) {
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
      // form that did not validate. Stripe's own message is the useful one.
      setError(result.error.message ?? 'That payment could not be completed.')
    } catch {
      // Thrown rather than returned when the request to Stripe never got
      // there. Left uncaught, the button stayed on "Working…" for good.
      setError(
        "We could not reach the card processor. Check your connection and try again; " +
          'if your card was charged, your confirmation email will say so.',
      )
    }
    setSubmitting(false)
  }

  return (
    <form onSubmit={submit} className="flex flex-col gap-4">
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
