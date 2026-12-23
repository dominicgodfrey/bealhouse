import { useState } from 'react'
import { useParams } from 'react-router'

import { addNote, deleteNote, fetchGuest } from '../../lib/console'
import { formatInstant } from '../../lib/admin'
import { ErrorNote } from '../../components/Layout'
import { useConsole, useConsoleAsync } from './Console'
import {
  Arriving,
  Button,
  ButtonLink,
  Card,
  ConfirmButton,
  Empty,
  Fields,
  Money,
  Screen,
  Section,
  StayCard,
  Textarea,
  report,
} from './ui'

/*
 * The guest list that used to live here is the reservations search now: one box
 * returning people and stays together, because "Sarah rang" is a name and not a
 * choice of tab. What stays here is one person's file, which the search links
 * into and which has no equivalent on the reservations side.
 */

/**
 * One guest's file: who they are, every stay, and what the owners wrote down.
 *
 * The notes are most of what a seven-room inn actually runs on and none of it
 * fits in a booking — which room they like, that the dog is fine, that they
 * always arrive late.
 */
export function GuestFile() {
  const { id = '' } = useParams()
  const guest = useConsoleAsync(() => fetchGuest(Number(id)), [id])

  return (
    <Screen
      title={guest.data?.guest.name ?? 'Guest'}
      subtitle={guest.data?.guest.email}
      // The guest list is the Bookings search now; "All guests" landed there
      // under another name.
      actions={<ButtonLink to="/admin/bookings">All bookings</ButtonLink>}
    >
      <Arriving what="this guest" answer={guest} />

      {guest.data && (
        <>
          <Card>
            <p className="text-sm text-neutral-600">
              <a href={`mailto:${guest.data.guest.email}`} className="underline">
                {guest.data.guest.email}
              </a>
              {guest.data.guest.phone && (
                <>
                  {' · '}
                  <a href={`tel:${guest.data.guest.phone}`} className="underline">
                    {guest.data.guest.phone}
                  </a>
                </>
              )}
            </p>
            <p className="text-sm text-neutral-600">
              {guest.data.guest.stays === 0
                ? 'No completed stays.'
                : `${guest.data.guest.stays} ${
                    guest.data.guest.stays === 1 ? 'stay' : 'stays'
                  }, `}
              {guest.data.guest.stays > 0 && (
                <>
                  <Money cents={guest.data.guest.lifetimeCents} /> collected.
                </>
              )}
            </p>
          </Card>

          <Notes
            guestId={guest.data.guest.id}
            notes={guest.data.notes}
            onChanged={guest.reload}
          />

          <Section title="Stays">
            {guest.data.bookings.length === 0 ? (
              <Empty>No bookings.</Empty>
            ) : (
              guest.data.bookings.map((stay) => (
                <StayCard key={stay.code} stay={stay} status />
              ))
            )}
          </Section>
        </>
      )}
    </Screen>
  )
}

function Notes({
  guestId,
  notes,
  onChanged,
}: {
  guestId: number
  notes: { id: number; body: string; author?: string; at: string }[]
  onChanged: () => void
}) {
  const { refresh } = useConsole()
  const [body, setBody] = useState('')
  const [working, setWorking] = useState(false)
  const [error, setError] = useState<Error | null>(null)

  async function submit() {
    setWorking(true)
    setError(null)
    try {
      await addNote(guestId, body)
      setBody('')
    } catch (err) {
      report(err, refresh, setError)
    } finally {
      // After a failure too: it may have been done and only the answer lost,
      // and then the note is in the list under the box still holding it.
      onChanged()
      setWorking(false)
    }
  }

  async function drop(noteId: number) {
    setError(null)
    try {
      await deleteNote(guestId, noteId)
    } catch (err) {
      report(err, refresh, setError)
    } finally {
      onChanged()
    }
  }

  return (
    <Section title="Notes" note="Only you and the other phone can see these.">
      <Card>
        {error && <ErrorNote error={error} />}
        {/* Shut while it saves: the box is emptied when the answer comes. */}
        <Fields busy={working}>
          <Textarea
            rows={3}
            value={body}
            onChange={(e) => setBody(e.target.value)}
            placeholder="Prefers the back of the house. Allergic to feather pillows."
          />
        </Fields>
        <Button kind="primary" onClick={submit} disabled={working || !body.trim()}>
          {working ? 'Saving…' : 'Add a note'}
        </Button>
      </Card>

      {notes.map((note) => (
        <Card key={note.id}>
          <p className="text-sm whitespace-pre-wrap">{note.body}</p>
          <p className="text-xs text-neutral-500">
            {note.author ? `${note.author} · ` : ''}
            {formatInstant(note.at)}
          </p>
          <ConfirmButton
            confirm="Yes, delete the note"
            keep="Keep it"
            onConfirm={() => drop(note.id)}
          >
            Delete
          </ConfirmButton>
        </Card>
      ))}
    </Section>
  )
}
