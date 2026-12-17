import { Elements, PaymentElement, useElements, useStripe } from '@stripe/react-stripe-js'
import { loadStripe } from '@stripe/stripe-js/pure'
// The type only: `import type` is erased at compile time, so this is not the
// side-effecting import the line above exists to avoid. /pure exports the
// function and not the types.
import type { PaymentIntentResult, Stripe } from '@stripe/stripe-js'
import { useEffect, useRef, useState } from 'react'
import { useNavigate, useParams } from 'react-router'

import { collectPayment, fetchStay, type CardPayment } from '../../lib/console'
import { devPay } from '../../lib/api'
import { formatCents } from '../../lib/money'
import { ErrorNote, Loading } from '../../components/Layout'
import { useConsoleAsync } from './Console'
import { Aside, Button, ButtonLink, Card, Screen } from './ui'

/**
 * Taking a card the guest is reading out over the telephone.
 *
 * **The number never reaches this application.** What is on screen is Stripe's
 * own form, in their iframe, and the details go from it to Stripe directly —
 * exactly as they do when a guest pays on the website. This bundle cannot read
 * the field, this server never sees the digits, and there is no endpoint
 * anywhere in it that would accept them. That is what keeps the inn inside PCI
 * SAQ-A, and it is not a detail to trade away for a form that looks more like
 * the one at the front desk.
 *
 * The payment is declared to Stripe as a telephone order, which is what stops
 * the bank sending a 3-D Secure challenge — that challenge goes to the guest's
 * phone, and the guest is on the phone, talking to the person at the keyboard.
 */
export function Collect() {
  const { code = '' } = useParams()
  const payment = useConsoleAsync(() => collectPayment(code), [code])

  return (
    <Screen
      title="Take a card"
      subtitle={
        <>
          Booking <span className="font-mono">{code}</span>
        </>
      }
      actions={
        <ButtonLink to={`/admin/bookings/${code}`}>Back to the booking</ButtonLink>
      }
    >
      {payment.loading && !payment.data && <Loading what="the card form" />}
      {payment.error && <ErrorNote error={payment.error} />}
      {payment.data && <Form payment={payment.data} code={code} />}
    </Screen>
  )
}

/**
 * loadStripe fetches a script and should happen once per key, not once per
 * render. Cached here rather than at module scope because the key arrives with
 * the payment rather than being baked into the build.
 *
 * `/pure` for the reason Pay.tsx gives at length: the plain import fetches
 * js.stripe.com as a side effect, and in a bundle with no route splitting that
 * means every page on the public site. Both call sites have to use it — one
 * plain import anywhere puts the script back on all of them.
 */
const stripeByKey = new Map<string, Promise<Stripe | null>>()

/**
 * Null rather than a rejection when Stripe.js cannot be fetched, as on the pay
 * page (SWEEPWEB-2): `<Elements>` has no handler for a rejected promise, so it
 * surfaced as an uncaught error. A failure is forgotten, so opening the screen
 * again fetches again rather than replaying it (P7-WEB-3).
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

function Form({ payment, code }: { payment: CardPayment; code: string }) {
  return (
    <>
      <Card>
        <p className="text-lg font-medium">{formatCents(payment.amountCents)}</p>
        <p className="text-sm text-neutral-600">
          The amount is the booking's, not something typed here, and the same figure the guest would
          see paying it themselves.
        </p>
      </Card>

      <Aside>
        Read the card details into the form below as the guest gives them. They go straight to
        Stripe from this page; nothing about the card is stored by the inn, and nobody here can see
        the number afterwards.
      </Aside>

      {payment.devPayment ? (
        <StandIn code={code} />
      ) : (
        <CardElements payment={payment} code={code} />
      )}
    </>
  )
}

function CardElements({ payment, code }: { payment: CardPayment; code: string }) {
  // One promise for the life of the form: `<Elements>` takes its stripe prop
  // once, and asking again on each render after a failed fetch would fetch
  // again each time.
  const [stripe] = useState(() => stripeFor(payment.publishableKey))

  return (
    <Elements stripe={stripe} options={{ clientSecret: payment.clientSecret }}>
      <CardForm code={code} amountCents={payment.amountCents} />
    </Elements>
  )
}

/**
 * How long the form waits for the payment to reach the booking before showing
 * the booking anyway, and how often it looks.
 */
const RECORDING_WAIT_MS = 30_000
const RECORDING_POLL_MS = 2_000

/**
 * Waits for a payment Stripe has taken to be recorded against the booking.
 *
 * Stripe tells the inn by webhook, a moment after the card form says yes. The
 * booking screen used to open straight away, in that moment, still showing
 * the money as outstanding with "Take a card now" under it — which reads as a
 * card that did not go through, to somebody with the guest still on the line
 * (P3-OWNER-3). True when it landed, false when the wait ran out first.
 */
async function recorded(
  code: string,
  outstandingBefore: number,
  wanted: () => boolean,
): Promise<boolean> {
  const until = Date.now() + RECORDING_WAIT_MS
  while (Date.now() < until && wanted()) {
    try {
      const detail = await fetchStay(code)
      if (detail.stay.outstandingCents < outstandingBefore) return true
    } catch {
      // A dropped connection while waiting is no reason to stop waiting.
    }
    await new Promise((resolve) => setTimeout(resolve, RECORDING_POLL_MS))
  }
  return false
}

/** What the booking screen is told when the card went through. */
export type CardTaken = { cardTakenCents: number; recorded: boolean }

function CardForm({ code, amountCents }: { code: string; amountCents: number }) {
  const stripe = useStripe()
  const elements = useElements()
  const navigate = useNavigate()

  const [working, setWorking] = useState(false)
  const [recording, setRecording] = useState(false)
  const [error, setError] = useState<Error | null>(null)

  // Whether the owner is still on this screen. The wait below runs for up to
  // half a minute after the card is taken, and an owner who had gone on to
  // another screen meanwhile was taken back to the booking when it ended.
  const here = useRef(true)
  useEffect(() => {
    here.current = true
    return () => {
      here.current = false
    }
  }, [])

  async function submit(e: React.FormEvent) {
    e.preventDefault()
    if (!stripe || !elements) return

    setWorking(true)
    setError(null)

    // redirect: 'if_required' rather than a return URL, because the owner is
    // standing at this screen with a guest on the telephone. Nothing here should
    // navigate away to a bank's page — and with a telephone order there is
    // nobody at the far end who could complete one if it did.
    let result: PaymentIntentResult
    try {
      result = await stripe.confirmPayment({ elements, redirect: 'if_required' })
    } catch (err) {
      // Thrown rather than returned when the request to Stripe never got
      // there. Left uncaught, the button stayed on "Taking the payment…" for
      // good with the guest still on the line (P7-WEB-3).
      setError(err instanceof Error ? err : new Error('That did not work.'))
      setWorking(false)
      return
    }

    if (result.error) {
      setError(new Error(result.error.message ?? 'That card was refused.'))
      setWorking(false)
      return
    }

    // Nothing here confirms anything. The webhook records the money against the
    // booking, exactly as it does for a guest paying on the website, so a
    // browser closed at the wrong moment costs nothing. What this does is wait
    // for that to happen before showing the booking, so the screen it opens on
    // is not one still asking for the money.
    setRecording(true)
    const landed = await recorded(code, amountCents, () => here.current)
    if (!here.current) return
    navigate(`/admin/bookings/${code}`, {
      state: { cardTakenCents: amountCents, recorded: landed } satisfies CardTaken,
    })
  }

  return (
    <form onSubmit={submit} className="flex flex-col gap-4">
      {error && <ErrorNote error={error} />}

      <div className="rounded-lg border border-neutral-200 bg-white p-4">
        <PaymentElement />
      </div>

      <Button kind="primary" type="submit" disabled={!stripe || working}>
        {recording
          ? 'Charged. Recording it against the booking…'
          : working
            ? 'Taking the payment…'
            : 'Charge this card'}
      </Button>

      <p className="text-sm text-neutral-600">
        If it is refused, nothing has been taken and the booking is unaffected; the room is still
        theirs and you can try another card or send them a link instead.
      </p>
    </form>
  )
}

/**
 * The stand-in against the development processor.
 *
 * No card form, because there is no processor to mount one against. The button
 * behind it builds a properly signed webhook delivery and sends it through the
 * same handler, signature check and state machine a real payment would use — so
 * everything past this point is exercised for real even though no money exists.
 */
function StandIn({ code }: { code: string }) {
  const navigate = useNavigate()
  const [working, setWorking] = useState(false)
  const [error, setError] = useState<Error | null>(null)

  async function submit() {
    setWorking(true)
    setError(null)
    try {
      await devPay(code)
      navigate(`/admin/bookings/${code}`)
    } catch (err) {
      setError(err instanceof Error ? err : new Error('That did not work.'))
      setWorking(false)
    }
  }

  return (
    <Card tone="alarm">
      {error && <ErrorNote error={error} />}
      <p className="text-sm font-medium">
        This server has no card processor configured, so there is no card form.
      </p>
      <p className="text-sm">
        The button below records the payment as though a card had been taken. No money moves, and
        it exists only on a development machine.
      </p>
      <Button kind="danger" onClick={submit} disabled={working}>
        {working ? 'Recording…' : 'Pretend the card went through'}
      </Button>
    </Card>
  )
}
