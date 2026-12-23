import { useState } from 'react'

import {
  fetchEmailCopy,
  previewEmailCopy,
  resetEmailCopy,
  saveEmailCopy,
  type EmailCopy as Copy,
  type EmailPreview,
} from '../../lib/console'
import { ErrorNote } from '../../components/Layout'
import { useConsole, useConsoleAsync } from './Console'
import {
  Arriving,
  Aside,
  Button,
  Card,
  ConfirmButton,
  Field,
  Input,
  SaveOutcome,
  Screen,
  Textarea,
  report,
  useSaving,
} from './ui'

/**
 * The eight messages the inn sends.
 *
 * The words are the owner's, the same way room descriptions and photos are.
 * All eight ship with a starting draft written to be edited (they used to ship
 * blank), and this screen is where the owner's own sentences replace it. It
 * says out loud which messages are still going out in that draft, because a
 * draft nobody has read is one that reaches a guest.
 *
 * Two things are deliberately not editable here. The **layout** carries the
 * letterhead and the table scaffolding that survives Outlook, and one bad edit
 * to it breaks every message rather than the one on screen. The **fields** a
 * message can mention are fixed by the payload the server builds — the list
 * below each box is the whole of what is available.
 */
export function EmailCopy() {
  const copies = useConsoleAsync(fetchEmailCopy, [])

  const unwritten = copies.data?.filter((c) => !c.edited).length ?? 0

  return (
    <Screen title="Email" subtitle="What guests read when the inn writes to them.">
      <Arriving what="the messages" answer={copies} />

      {unwritten > 0 && (
        <p className="rounded-lg border border-amber-300 bg-amber-50 px-4 py-3 text-sm text-amber-900">
          {/* "Placeholders" was untrue: every message ships as a finished
              letter, written as a starting point. What the owner needs to know
              is that guests are reading words nobody here has checked (WALK-8). */}
          {unwritten === 1
            ? 'One message still goes out in the wording the site came with. Read it and change anything that does not sound like you.'
            : `${unwritten} messages still go out in the wording the site came with. Read each one and change anything that does not sound like you.`}
        </p>
      )}

      <Aside>
        What you save is used from the very next email. Wording with a mistake that would stop an
        email going out is refused when you save it, rather than when a guest is waiting for it.
      </Aside>

      {copies.data?.map((copy) => <Message key={copy.name} copy={copy} onChanged={copies.reload} />)}
    </Screen>
  )
}

const titles: Record<string, string> = {
  booking_confirmation: 'Booking confirmation',
  balance_receipt: 'Balance receipt',
  balance_failed: 'The card was refused',
  cancellation_refund: 'Cancellation and refund',
  owner_notification: 'Your own copy of a new booking',
  owner_balance_failed: 'Your notice that a balance was refused',
  checkout_reminder: 'The morning they leave',
  payment_request: 'A request to pay',
  refund_sent: 'A refund on its way',
  owner_refund_failed: 'Your notice that a refund failed',
}

function Message({ copy, onChanged }: { copy: Copy; onChanged: () => void }) {
  const { refresh } = useConsole()
  const [open, setOpen] = useState(false)
  // The message as it is kept, until something is typed over it.
  const [typed, setDraft] = useState<Copy | null>(null)
  const draft = typed ?? copy
  const saving = useSaving(refresh)

  // Preview state is separate from the save's, because looking at a message is
  // not a step towards keeping it: either can be in flight without the other
  // and a failure in one must not be reported as a failure of the other.
  const [preview, setPreview] = useState<EmailPreview | null>(null)
  const [previewing, setPreviewing] = useState(false)
  const [previewError, setPreviewError] = useState<Error | null>(null)

  if (!open) {
    return (
      <Card>
        <div className="flex flex-wrap items-baseline justify-between gap-2">
          <span className="font-medium">{titles[copy.name] ?? copy.name}</span>
          {!copy.edited && (
            <span className="rounded-full bg-amber-100 px-2 py-0.5 text-xs font-medium whitespace-nowrap text-amber-900">
              Original wording
            </span>
          )}
        </div>
        {/* As a guest reads it, not the template source with its {{…}}. */}
        <p className="text-sm text-neutral-600">{copy.sampleSubject || copy.subject}</p>
        <Button onClick={() => setOpen(true)}>Edit</Button>
      </Card>
    )
  }

  return (
    <Card>
      <span className="font-medium">{titles[copy.name] ?? copy.name}</span>

      <Field label="Subject">
        <Input
          value={draft.subject}
          onChange={(e) => {
            setDraft({ ...draft, subject: e.target.value })
            saving.clear()
          }}
        />
      </Field>

      <Field label="Body">
        <Textarea
          rows={12}
          value={draft.body}
          onChange={(e) => {
            setDraft({ ...draft, body: e.target.value })
            saving.clear()
          }}
          // Small type on a laptop only: under 16px a phone zooms the page.
          className="font-mono sm:text-xs"
        />
      </Field>

      {/*
        Read off the payload struct on the server rather than listed here, so it
        cannot drift from what the message actually carries. A name not in this
        list renders as nothing, silently — which is exactly the mistake a stale
        hand-kept list would cause.
      */}
      <div className="rounded-lg bg-neutral-50 p-3 text-xs">
        <p className="mb-1 font-medium">What this message knows about the booking</p>
        <p className="flex flex-wrap gap-x-3 gap-y-1 font-mono text-neutral-600">
          {copy.fields.map((field) => (
            <span key={field.name} className="min-w-0">
              {field.list
                ? `{{range .Data.${field.name}}}…{{end}}`
                : `{{.Data.${field.name}}}`}
            </span>
          ))}
        </p>
        <p className="mt-2 text-neutral-600">
          Money and dates arrive already written out (“$1,240.00”, “Monday, June 14, 2027”), so
          they read the same here as they do on the booking page. A field that is empty on this
          particular booking, like the balance on a stay paid in full, is how the copy can tell the
          two cases apart: <code>{'{{if .Data.BalanceDue}}'}</code>.
        </p>
      </div>

      {preview && (
        <div className="flex flex-col gap-2">
          <div className="flex flex-wrap items-baseline justify-between gap-2">
            <span className="text-sm font-medium">Subject: {preview.subject}</span>
            <button
              type="button"
              onClick={() => setPreview(null)}
              className="text-sm text-neutral-600 underline"
            >
              Hide
            </button>
          </div>

          {/*
            Sandboxed, and deliberately without allow-scripts or
            allow-same-origin: this is the owner's own markup, but it is markup
            being rendered by the console, and a preview has no business being
            able to reach the session it is previewed from. Email HTML has no
            scripts in it anyway — anything that needed them would not survive a
            mail client either.
          */}
          <iframe
            title="What the message looks like"
            sandbox=""
            srcDoc={preview.html}
            className="h-96 w-full rounded-lg border border-neutral-300 bg-white"
          />

          <p className="text-xs text-neutral-500">
            Shown with a made-up booking (Sample Guest, code SAMPLE), not a real one. The figures
            are invented.
          </p>
        </div>
      )}

      <div className="flex flex-wrap gap-2">
        <Button
          kind="primary"
          onClick={() =>
            saving.run(async () => {
              await saveEmailCopy(draft.name, draft.subject, draft.body)
              onChanged()
            })
          }
          disabled={saving.working}
        >
          {saving.working ? 'Saving…' : 'Save'}
        </Button>

        {/*
          Its own busy flag rather than the save's. A preview that disabled the
          Save button while it ran would read as though looking at the message
          were a step on the way to keeping it.
        */}
        <Button
          onClick={async () => {
            setPreviewing(true)
            setPreviewError(null)
            try {
              setPreview(await previewEmailCopy(draft.name, draft.subject, draft.body))
            } catch (err) {
              setPreview(null)
              report(err, refresh, setPreviewError)
            } finally {
              setPreviewing(false)
            }
          }}
          disabled={previewing}
        >
          {previewing ? 'Getting it ready…' : 'See what it looks like'}
        </Button>

        <Button onClick={() => setOpen(false)}>Close</Button>
      </div>

      {/* Under the buttons, where the owner is looking when they press one. */}
      {previewError && <ErrorNote error={previewError} />}
      <SaveOutcome saving={saving} saved="Saved. The next email uses it." />

      {/* Throws away the owner's wording, so it asks first. */}
      {copy.edited && (
        <ConfirmButton
          confirm="Yes, put the original back"
          consequence="Your wording for this email is thrown away and the original is sent instead."
          working={saving.working}
          workingLabel="Putting it back…"
          onConfirm={() =>
            saving.run(async () => {
              await resetEmailCopy(draft.name)
              // The thrown-away wording goes from here too, or the editor opens
              // on it again and the next Save puts it back.
              setDraft(null)
              setPreview(null)
              setOpen(false)
              onChanged()
            })
          }
        >
          Put the original back
        </ConfirmButton>
      )}
    </Card>
  )
}
