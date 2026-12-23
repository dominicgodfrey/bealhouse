import type { Page } from '@playwright/test'

/**
 * A stand-in for js.stripe.com, so that a test can see what the pages do with
 * an answer from Stripe the fake processor never gives.
 *
 * Only the parts the two card forms touch: the four functions
 * @stripe/react-stripe-js looks for before it believes the object, an element
 * that says it is ready or that it could not load, and the answers named here.
 * No card, no account, and nothing leaves the browser.
 */
export type StripeAnswers = {
  /** What the card form does once mounted. */
  form: 'ready' | 'loaderror'
  /** What `confirmPayment` resolves to. */
  confirm?: unknown
  /** The payment sends the browser away, so `confirmPayment` never answers. */
  leaves?: boolean
  /** Where the payment has got to, for a page that asks. */
  paymentStatus: string
}

export async function fakeStripe(page: Page, answers: StripeAnswers): Promise<void> {
  await page.route('https://js.stripe.com/**', (route) =>
    route.fulfill({ contentType: 'application/javascript', body: script(answers) }),
  )
}

function script(answers: StripeAnswers): string {
  return `
(() => {
  const answers = ${JSON.stringify(answers)}
  const intent = { id: 'pi_e2e', object: 'payment_intent', status: answers.paymentStatus }

  function element() {
    const heard = {}
    const say = (name, event) => (heard[name] || []).forEach((f) => f(event))
    const self = {
      on(name, f) { (heard[name] = heard[name] || []).push(f); return self },
      off(name, f) { heard[name] = (heard[name] || []).filter((g) => g !== f); return self },
      once(name, f) { return self.on(name, f) },
      mount(node) {
        node.textContent = 'Card form'
        // Later than the mount, as the real one is: the listeners go on after it.
        setTimeout(() => {
          if (answers.form === 'ready') say('ready', { elementType: 'payment' })
          else say('loaderror', {
            elementType: 'payment',
            error: { type: 'invalid_request_error', message: 'This payment cannot be used.' },
          })
        }, 200)
      },
      update() {}, unmount() {}, destroy() {}, focus() {}, blur() {}, clear() {},
    }
    return self
  }

  window.Stripe = function () {
    const none = async () => ({})
    return {
      elements() {
        let made = null
        const group = {
          create() { made = element(); return made },
          getElement() { return made },
          update() {}, fetchUpdates: none, submit: none,
          on() { return group }, off() { return group },
        }
        return group
      },
      createToken: none, createPaymentMethod: none, confirmCardPayment: none,
      confirmPayment: () => answers.leaves
        ? new Promise(() => {})
        : Promise.resolve(answers.confirm || { paymentIntent: intent }),
      retrievePaymentIntent: async () => ({ paymentIntent: intent }),
      registerAppInfo() {}, _registerWrapper() {},
    }
  }
  window.Stripe.version = 'dahlia'
})()
`
}
