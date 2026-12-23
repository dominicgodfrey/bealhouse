import { loadStripe } from '@stripe/stripe-js/pure'
// The type only: `import type` is erased at compile time, so this is not the
// side-effecting import the line above exists to avoid. /pure exports the
// function and not the types.
import type { Stripe, StripeError } from '@stripe/stripe-js'

/**
 * Stripe.js, loaded once per publishable key, for the two card forms: the
 * guest's pay page and the console's Collect screen. One loader rather than a
 * copy in each, because the copies drifted — Collect's never got the
 * SWEEPWEB-2 fix below and cached a failed load for the life of the page.
 *
 * loadStripe fetches a script and should happen once per key, not once per
 * render. Cached per key rather than loaded once at module scope, because the
 * key arrives with the payment rather than being baked into the build — the
 * same bundle has to work against test keys, live keys, and no keys at all.
 *
 * **The import is `/pure` and that is the load-bearing part.** Importing
 * `@stripe/stripe-js` fetches js.stripe.com as a side effect of the import
 * itself, which its own README says plainly. This app was one bundle with no
 * route splitting then, so that side effect ran on every page — the home page,
 * the rooms, the restaurant — and brought Stripe's fraud beacon and its
 * m.stripe.com cookie with it. Lighthouse on the home page is what found it:
 * two Best Practices failures, both this. Only the two lazy card-form chunks
 * import this file, and one plain import anywhere the entry bundle reaches
 * would put the script back on every page.
 *
 * It was doing that while the inn had no Stripe account at all. Loading it
 * everywhere is Stripe's own recommendation, because browsing signal makes
 * their fraud detection better — but that is a trade to make deliberately for a
 * seven-room inn, not one to inherit from an import, and it sits badly beside
 * self-hosting the webfonts to keep a third party off the critical path.
 *
 * `/pure` moves the fetch to the first `loadStripe` call, so Stripe.js loads on
 * the pay page and the console's Collect screen and nowhere else. To give up
 * the remaining signal as well, `loadStripe.setLoadParameters({
 * advancedFraudSignals: false })` — that one moves fraud liability and is not
 * ours to take quietly.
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
export function stripeFor(publishableKey: string): Promise<Stripe | null> {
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
 * Whether the payment behind a card form has gone through, for a form that has
 * just been handed an error.
 *
 * An error is not always a refusal. When the answer to a charge that worked is
 * lost on the way back, Stripe.js reports a connection error; and pressing
 * again is refused because the payment has already succeeded. Shown as they
 * come, both send somebody who has paid to look for another card.
 *
 * The error carries the payment when Stripe answered at all, and otherwise it
 * is asked for. False when it cannot be found out: the error stands.
 */
export async function alreadyTaken(
  stripe: Pick<Stripe, 'retrievePaymentIntent'>,
  clientSecret: string,
  error?: Pick<StripeError, 'type' | 'payment_intent'>,
): Promise<boolean> {
  if (error?.payment_intent) return error.payment_intent.status === 'succeeded'
  // The form was not filled in, so nothing was sent.
  if (error?.type === 'validation_error') return false
  try {
    const { paymentIntent } = await stripe.retrievePaymentIntent(clientSecret)
    return paymentIntent?.status === 'succeeded'
  } catch {
    return false
  }
}
