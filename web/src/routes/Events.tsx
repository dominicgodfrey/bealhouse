import { useState } from 'react'
import { Link } from 'react-router'

import { fetchEvents, fetchPageCopy, paragraphs, submitInquiry, type EventItem } from '../lib/site'
import { formatLong } from '../lib/dates'
import { useAsync } from '../lib/useAsync'
import { ErrorNote, Layout, Loading, Prose, settled } from '../components/Layout'
import { Gallery, fromPagePhotos } from '../components/Gallery'
import { Honeypot } from '../components/Honeypot'
import { Photo } from '../components/Photo'
import { Field } from '../components/Field'
import { buttonPrimary, fieldInput, inlineLink } from '../components/ui'

/**
 * The events business: what is on, and the form that starts a conversation.
 *
 * Deliberately not a booking flow. Decision #11 puts event booking and deposits
 * out of scope, so this collects an inquiry and the owner answers it — which is
 * how a wedding gets arranged anyway, and pretending otherwise would mean
 * building a second payment path for a case that has never been priced.
 */
export function Events() {
  const events = useAsync(fetchEvents, [])
  const copy = useAsync(() => fetchPageCopy('events'), [])
  const ready = settled(events, copy)

  return (
    <Layout title="Events">
      <div className="flex flex-col gap-10">
        <div className="flex flex-col items-center gap-3 text-center">
          <h1 className="text-3xl font-semibold tracking-tight sm:text-4xl">Events</h1>
          {ready && copy.data && (
            <Prose heading={copy.data.heading} paragraphs={paragraphs(copy.data.body)} />
          )}
        </div>

        {/*
          The page's own photographs, which are of the rooms gatherings happen
          in. Separate from an event's photographs below — those belong to one
          dated thing and disappear with it, these describe the business.
        */}
        {ready && copy.data && <Gallery photos={fromPagePhotos(copy.data.photos)} eager />}

        {!ready && <Loading what="the events" page />}
        {ready && events.error && <ErrorNote error={events.error} />}

        {ready && events.data && events.data.length > 0 && (
          <section className="flex flex-col gap-6">
            <h2 className="text-center text-2xl font-semibold tracking-tight">Coming up</h2>
            <div className="grid gap-6 sm:grid-cols-2">
              {events.data.map((event, i) => <Card key={i} event={event} />)}
            </div>
          </section>
        )}

        {/* After the list, not before it: drawn first, the form was pushed down
            the screen by the events arriving over it. */}
        {ready && <InquiryForm />}
      </div>
    </Layout>
  )
}

function Card({ event }: { event: EventItem }) {
  const photo = event.photos[0]

  return (
    <article className="flex flex-col gap-3 rounded-lg border border-sienna-line bg-sienna p-4">
      {photo && (
        <Photo
          src={photo.path}
          alt={photo.alt}
          sources={photo}
          sizes="(min-width: 640px) 45vw, 100vw"
          className="aspect-[4/3] w-full rounded object-cover"
        />
      )}

      <div className="flex flex-col gap-1">
        <h3 className="text-lg font-semibold tracking-tight">{event.title}</h3>
        {event.happensOn && (
          <p className="text-sm text-neutral-600">{formatLong(event.happensOn)}</p>
        )}
      </div>

      {event.description && (
        <p className="text-sm whitespace-pre-wrap text-neutral-700">{event.description}</p>
      )}

      {/*
        Everything after the first photo, as a gallery. Alt text is required on
        every one of them — the column is NOT NULL — so a screen reader gets a
        description rather than a filename.
      */}
      {event.photos.length > 1 && (
        <div className="grid grid-cols-3 gap-2">
          {event.photos.slice(1).map((p, i) => (
            <Photo
              key={i}
              src={p.path}
              alt={p.alt}
              sources={p}
              // Three across, whatever the viewport.
              sizes="(min-width: 640px) 15vw, 30vw"
              className="aspect-square w-full rounded object-cover"
            />
          ))}
        </div>
      )}
    </article>
  )
}

/**
 * The one thing on this whole public site, other than booking a room, that
 * writes anything.
 *
 * It inserts a row and stops. No email goes out, nothing is charged, and there
 * is no confirmation beyond the sentence below — because the honest promise is
 * that a person will read it and reply, and a system that said more than that
 * would be saying something it cannot keep.
 */
function InquiryForm() {
  const [form, setForm] = useState({
    name: '',
    email: '',
    phone: '',
    eventDate: '',
    partySize: 0,
    message: '',
    website: '',
  })
  const [working, setWorking] = useState(false)
  const [error, setError] = useState<Error | null>(null)
  const [sent, setSent] = useState(false)

  function set<K extends keyof typeof form>(key: K, value: (typeof form)[K]) {
    setForm((f) => ({ ...f, [key]: value }))
  }

  async function submit(e: React.FormEvent) {
    e.preventDefault()
    setWorking(true)
    setError(null)
    try {
      await submitInquiry(form)
      setSent(true)
    } catch (err) {
      setError(err instanceof Error ? err : new Error('Something went wrong.'))
    } finally {
      setWorking(false)
    }
  }

  if (sent) {
    return (
      <section className="rounded-lg border border-sienna-line bg-sienna p-6">
        {/* Focused when it appears: the button that was pressed has gone, and
            focus left on nothing tells a screen reader user nothing. */}
        <h2
          ref={(el) => el?.focus()}
          tabIndex={-1}
          className="text-2xl font-semibold tracking-tight outline-none"
        >
          Thank you
        </h2>
        <p className="mt-2 max-w-prose text-neutral-700">
          We have your message and one of us will write back. If it is urgent, the inn's phone is
          the faster route.
        </p>
      </section>
    )
  }

  return (
    <section className="flex flex-col gap-4 rounded-lg border border-sienna-line bg-sienna p-6">
      {/*
        The form's own heading is centred; the fields under it are not, for the
        same reason the search is not.
      */}
      <div className="flex flex-col items-center gap-1 text-center">
        <h2 className="text-2xl font-semibold tracking-tight">Tell us about it</h2>
        <p className="max-w-prose text-sm text-neutral-600">
          A rough date and a rough number is enough to start. Nothing here books anything or takes a
          payment. We will read it and write back as soon as we can.
        </p>
      </div>

      <form onSubmit={submit} className="flex flex-col gap-4">
        <Honeypot value={form.website} onChange={(v) => set('website', v)} />
        <div className="grid gap-4 sm:grid-cols-2">
          <Field label="Your name">
            <input
              required
              maxLength={200}
              value={form.name}
              onChange={(e) => set('name', e.target.value)}
              autoComplete="name"
              className={fieldInput}
            />
          </Field>
          <Field label="Email">
            <input
              required
              type="email"
              maxLength={254}
              value={form.email}
              onChange={(e) => set('email', e.target.value)}
              autoComplete="email"
              className={fieldInput}
            />
          </Field>
          <Field label="Phone" optional>
            {/* tel, as on the contact form and the booking form: a phone gets
                its number pad and the browser can offer the guest's own. */}
            <input
              type="tel"
              maxLength={40}
              value={form.phone}
              onChange={(e) => set('phone', e.target.value)}
              autoComplete="tel"
              className={fieldInput}
            />
          </Field>
          <Field label="Roughly when?" optional>
            <input
              type="date"
              value={form.eventDate}
              onChange={(e) => set('eventDate', e.target.value)}
              className={fieldInput}
            />
          </Field>
          <Field label="Roughly how many people?" optional>
            <input
              type="number"
              min={1}
              value={form.partySize || ''}
              onChange={(e) => set('partySize', Number(e.target.value))}
              className={fieldInput}
            />
          </Field>
        </div>

        <Field label="What are you thinking of?" optional>
          <textarea
            rows={5}
            maxLength={4000}
            value={form.message}
            onChange={(e) => set('message', e.target.value)}
            className={fieldInput}
          />
        </Field>

        {/* Beside the button that was pressed, not above a form a phone has
            scrolled past: there, a refusal was announced and never seen. */}
        {error && <ErrorNote error={error} />}

        <button
          type="submit"
          disabled={working}
          className={`self-start ${buttonPrimary}`}
        >
          {working ? 'Sending…' : 'Send it'}
        </button>

        <p className="text-xs text-neutral-500">
          What you send is kept so we can reply to it. The{' '}
          <Link to="/policies#privacy" className={inlineLink}>
            policies
          </Link>{' '}
          say what we keep and how to have it deleted.
        </p>
      </form>
    </section>
  )
}
