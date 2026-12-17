import { useRef, useState, type FormEvent } from 'react'

import { submitInquiry, type NewInquiry } from '../lib/site'

/**
 * Sending one of the two public forms that write to the owner's inbox: the
 * contact form on the about page and the events inquiry.
 *
 * They were one copy each of the same twenty lines, and the busy flag is the
 * second guard against a message going twice: the button is disabled while it
 * sends, and a press or an Enter that arrives before it has redrawn as
 * disabled is turned away here.
 */
export function useInquiry() {
  const [working, setWorking] = useState(false)
  const [error, setError] = useState<Error | null>(null)
  const [sent, setSent] = useState(false)
  const busy = useRef(false)

  async function send(event: FormEvent, inquiry: NewInquiry) {
    event.preventDefault()
    if (busy.current) return
    busy.current = true
    setWorking(true)
    setError(null)
    try {
      await submitInquiry(inquiry)
      setSent(true)
    } catch (err) {
      setError(err instanceof Error ? err : new Error('Something went wrong.'))
    } finally {
      busy.current = false
      setWorking(false)
    }
  }

  return { working, error, sent, send }
}

/** What either form turns into once its message is in. */
export function ThankYou() {
  return (
    <section className="flex flex-col gap-2 rounded-lg border border-sienna-line bg-sienna p-6">
      {/* Focused when it appears: the button that was pressed has gone, and
          focus left on nothing tells a screen reader user nothing. */}
      <h2
        ref={(el) => el?.focus()}
        tabIndex={-1}
        className="text-2xl font-semibold tracking-tight outline-none"
      >
        Thank you
      </h2>
      <p className="max-w-prose text-neutral-700">
        We have your message and one of us will write back. If it is urgent, the inn's phone is
        the faster route.
      </p>
    </section>
  )
}
