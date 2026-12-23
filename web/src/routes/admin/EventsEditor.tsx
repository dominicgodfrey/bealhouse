import { useEffect, useRef, useState } from 'react'

import {
  fetchEvents,
  fetchInquiries,
  saveEvents,
  setInquiryStatus,
  type EventItem,
  type Inquiry,
  type InquiryStatus,
} from '../../lib/console'
import { formatInstant } from '../../lib/admin'
import { formatDay } from '../../lib/dates'
import { ErrorNote } from '../../components/Layout'
import { useConsole, useConsoleAsync } from './Console'
import { Photos } from './Photos'
import {
  Arriving,
  Aside,
  Button,
  ButtonAnchor,
  Card,
  Choices,
  ConfirmButton,
  Empty,
  Field,
  Input,
  SaveOutcome,
  Screen,
  Textarea,
  report,
  useSaving,
} from './ui'

/**
 * An event, and a name of its own while the screen is open. Known by its place
 * in the list, a photograph that finished uploading after an event above was
 * removed would go to whichever event had moved into that place.
 */
type Kept = { key: number; event: EventItem }

/**
 * The events business: what is on, and its gallery.
 *
 * Drafting and publishing are different acts, so an unpublished event is
 * invisible on the public page and visible here — an owner sketching out next
 * summer must not accidentally announce it.
 */
export function EventsEditor() {
  const { refresh } = useConsole()
  const loaded = useConsoleAsync(fetchEvents, [])
  const saving = useSaving(refresh)

  const [events, setEvents] = useState<Kept[] | null>(null)
  const named = useRef(0)
  const name = (event: EventItem) => ({ key: named.current++, event })

  useEffect(() => {
    if (loaded.data) setEvents(loaded.data.map(name))
  }, [loaded.data])

  function update(change: (now: Kept[]) => Kept[]) {
    setEvents((now) => now && change(now))
    saving.clear()
  }

  return (
    <Screen title="Events" subtitle="What is happening at the inn.">
      <Arriving what="events" answer={loaded} />

      <Aside>
        Only published events appear on the site, and only until their date has passed. Guests
        cannot book an event on the site: the events page sends you a message, which you find
        under Messages, and you answer it.
      </Aside>

      {events?.length === 0 && <Empty>No events yet.</Empty>}

      {events?.map(({ key, event }) => (
        <EventCard
          key={key}
          event={event}
          onChange={(change) =>
            update((now) => now.map((e) => (e.key === key ? { key, event: change(e.event) } : e)))
          }
          onRemove={() => update((now) => now.filter((e) => e.key !== key))}
        />
      ))}

      {events && (
        <div className="flex flex-wrap gap-2">
          <Button
            onClick={() => {
              const added = name({
                title: '',
                happensOn: '',
                description: '',
                published: false,
                photos: [],
              })
              update((now) => [...now, added])
            }}
          >
            Add an event
          </Button>
          <Button
            kind="primary"
            onClick={() => saving.run(() => saveEvents(events.map((e) => e.event)))}
            disabled={saving.working}
          >
            {saving.working ? 'Saving…' : 'Save events'}
          </Button>
        </div>
      )}

      <SaveOutcome saving={saving} saved="Saved. The events page shows it now." />
    </Screen>
  )
}

function EventCard({
  event,
  onChange,
  onRemove,
}: {
  event: EventItem
  /** Given what to do to the event, as Photos is, since an upload can end late. */
  onChange: (change: (event: EventItem) => EventItem) => void
  onRemove: () => void
}) {
  const set = (fields: Partial<EventItem>) => onChange((now) => ({ ...now, ...fields }))

  return (
    <Card>
      <Field label="Title">
        <Input value={event.title} onChange={(e) => set({ title: e.target.value })} />
      </Field>

      <Field label="Date" hint="Leave empty for something that runs all season.">
        <Input
          type="date"
          value={event.happensOn ?? ''}
          onChange={(e) => set({ happensOn: e.target.value })}
        />
      </Field>

      <Field label="Description">
        <Textarea
          rows={4}
          value={event.description}
          onChange={(e) => set({ description: e.target.value })}
        />
      </Field>

      <Photos
        photos={event.photos}
        onChange={(change) => onChange((now) => ({ ...now, photos: change(now.photos) }))}
      />

      <label className="flex items-center gap-2 text-sm font-medium">
        <input
          type="checkbox"
          checked={event.published}
          onChange={(e) => set({ published: e.target.checked })}
        />
        Published, visible on the site
      </label>

      <ConfirmButton
        confirm={`Yes, remove ${event.title || 'this event'}`}
        consequence="It comes off the site, with its photos, once you save events."
        onConfirm={onRemove}
      >
        Remove this event
      </ConfirmButton>
    </Card>
  )
}

/**
 * The inquiry inbox.
 *
 * Nothing here sends anything: the form on the public page inserts a row and
 * that is all it does, so this list is the whole system's memory of it. The
 * three statuses exist so an owner can tell what they have already answered
 * without keeping it in their head.
 */
export function Inquiries() {
  const [status, setStatus] = useState<string>('')
  const [kind, setKind] = useState<string>('')
  const inquiries = useConsoleAsync(
    () => fetchInquiries(status || undefined, kind || undefined),
    [status, kind],
  )

  return (
    <Screen
      title="Messages"
      subtitle="From the events page and the contact form."
      actions={
        // Filters, so they look like a choice and not like three black buttons
        // that each do something.
        <div className="flex flex-col gap-2 sm:items-end">
          <Choices
            label="Which messages"
            value={status}
            onChange={setStatus}
            options={[
              ['', 'All'],
              ['new', 'New'],
              ['contacted', 'Answered'],
              ['closed', 'Closed'],
            ]}
          />

          {/*
            One inbox with a filter rather than two screens. Both are messages a
            person reads and answers the same way, and a second screen is a
            second place to forget to look.
          */}
          <Choices
            label="From where"
            value={kind}
            onChange={setKind}
            options={[
              ['', 'Both kinds'],
              ['event', 'Events'],
              ['contact', 'Contact form'],
            ]}
          />
        </div>
      }
    >
      <Arriving what="messages" answer={inquiries} />
      {inquiries.data?.length === 0 && (
        <Empty>{status || kind ? 'No messages match that.' : 'No messages yet.'}</Empty>
      )}
      {inquiries.data?.map((inquiry) => (
        <InquiryCard key={inquiry.id} inquiry={inquiry} onChanged={inquiries.reload} />
      ))}
    </Screen>
  )
}

function InquiryCard({ inquiry, onChanged }: { inquiry: Inquiry; onChanged: () => void }) {
  const { refresh } = useConsole()
  const [error, setError] = useState<Error | null>(null)

  async function move(status: InquiryStatus) {
    setError(null)
    try {
      await setInquiryStatus(inquiry.id, status)
      onChanged()
    } catch (err) {
      report(err, refresh, setError)
    }
  }

  return (
    <Card>
      {error && <ErrorNote error={error} />}

      <div className="flex flex-wrap items-baseline justify-between gap-2">
        <span className="flex min-w-0 items-baseline gap-2">
          <span className="min-w-0 font-medium">{inquiry.name}</span>
          <span className="rounded bg-neutral-100 px-2 py-0.5 text-xs text-neutral-600">
            {inquiry.kind === 'contact' ? 'Contact form' : 'Events'}
          </span>
          {/* Under "All" there was no telling which were already answered. */}
          <span
            className={`rounded-full px-2 py-0.5 text-xs font-medium ${inquiryTones[inquiry.status]}`}
          >
            {inquiryWords[inquiry.status]}
          </span>
        </span>
        <span className="text-xs text-neutral-500">{formatInstant(inquiry.at)}</span>
      </div>

      <p className="text-sm">
        <a href={`mailto:${inquiry.email}`} className="underline">
          {inquiry.email}
        </a>
        {inquiry.phone && (
          <>
            {' · '}
            <a href={`tel:${inquiry.phone}`} className="whitespace-nowrap underline">
              {inquiry.phone}
            </a>
          </>
        )}
      </p>

      {/*
        Events only. A contact message has no date and no party size, and
        printing "no date given" against a question about parking is noise
        dressed up as information.
      */}
      {inquiry.kind !== 'contact' && (
        <p className="text-sm text-neutral-600">
          {inquiry.eventDate ? formatDay(inquiry.eventDate) : 'No date given'}
          {inquiry.partySize ? ` · about ${inquiry.partySize} people` : ''}
        </p>
      )}

      {inquiry.message && <p className="text-sm whitespace-pre-wrap">{inquiry.message}</p>}

      {/* Answering is the reason this card is open, and the only way to do it
          was to notice that the address above is a link (WALK-7). The reply
          is written in the owner's own mail app, which keeps the thread. */}
      <div className="flex flex-wrap gap-2">
        <ButtonAnchor href={replyHref(inquiry)}>Reply by email</ButtonAnchor>
        {inquiry.status !== 'contacted' && (
          <Button onClick={() => move('contacted')}>Mark answered</Button>
        )}
        {inquiry.status !== 'closed' && (
          <Button onClick={() => move('closed')}>Mark closed</Button>
        )}
        {inquiry.status !== 'new' && <Button onClick={() => move('new')}>Back to new</Button>}
      </div>
    </Card>
  )
}

/** A reply addressed and titled, for the phone's mail app to open. */
function replyHref(inquiry: { email: string; kind: string }): string {
  const subject =
    inquiry.kind === 'contact'
      ? 'Your message to The Beal House'
      : 'Your event inquiry to The Beal House'
  return `mailto:${inquiry.email}?subject=${encodeURIComponent(subject)}`
}

const inquiryWords: Record<InquiryStatus, string> = {
  new: 'New',
  contacted: 'Answered',
  closed: 'Closed',
}

const inquiryTones: Record<InquiryStatus, string> = {
  new: 'bg-amber-100 text-amber-900',
  contacted: 'bg-emerald-100 text-emerald-900',
  closed: 'bg-neutral-100 text-neutral-600',
}
