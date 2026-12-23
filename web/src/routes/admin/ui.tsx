import { useId, useRef, useState, type ReactNode } from 'react'
import { Link } from 'react-router'

import { ApiError } from '../../lib/api'
import { centsToInput, formatCents, inputToCents } from '../../lib/money'
import { formatDay, formatStay } from '../../lib/dates'
import type { BookingStatus, Stay } from '../../lib/console'
import { ErrorNote, Loading } from '../../components/Layout'
import { useConfirmFocus } from '../../lib/focus'
import type { Async } from '../../lib/useAsync'

/**
 * The console's shared furniture.
 *
 * Twelve screens, and without this each of them invents its own card border and
 * its own idea of what a disabled button looks like. More importantly, each of
 * them would invent its own answer to a 401 — and there is exactly one right
 * answer, which is not an error message.
 */

export function Screen({
  title,
  subtitle,
  actions,
  children,
}: {
  title: string
  subtitle?: ReactNode
  actions?: ReactNode
  children: ReactNode
}) {
  return (
    <div className="flex flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-3">
        <div className="flex min-w-0 flex-col gap-1">
          <h1 className="text-xl font-semibold tracking-tight">{title}</h1>
          {subtitle && <p className="text-sm text-neutral-600">{subtitle}</p>}
        </div>
        {actions}
      </header>
      {children}
    </div>
  )
}

export function Section({
  title,
  note,
  children,
}: {
  title: string
  note?: ReactNode
  children: ReactNode
}) {
  return (
    <section className="flex flex-col gap-3">
      <div className="flex flex-col gap-1">
        <h2 className="text-sm font-medium tracking-wide text-neutral-500 uppercase">{title}</h2>
        {note && <p className="text-sm text-neutral-600">{note}</p>}
      </div>
      <div className="flex flex-col gap-3">{children}</div>
    </section>
  )
}

export function Card({ children, tone }: { children: ReactNode; tone?: 'plain' | 'alarm' }) {
  const border = tone === 'alarm' ? 'border-red-300 bg-red-50' : 'border-neutral-200 bg-white'
  return <div className={`flex flex-col gap-3 rounded-lg border p-4 ${border}`}>{children}</div>
}

/**
 * What stands in for a screen's data until it is there: that it is coming, or
 * why it did not, with a button that asks again.
 *
 * The button matters more here than on the site. A tab pressed again does not
 * reload the screen it is already on, and a console on a phone's home screen
 * has no address bar to reload from.
 */
export function Arriving({ what, answer }: { what: string; answer: Async<unknown> }) {
  if (answer.error) return <ErrorNote error={answer.error} onAgain={answer.reload} />
  if (answer.loading && !answer.data) return <Loading what={what} />
  return null
}

/** Nothing here yet, said in a sentence rather than left as blank space. */
export function Empty({ children }: { children: ReactNode }) {
  return (
    <p className="rounded-lg border border-dashed border-neutral-300 px-4 py-6 text-center text-sm text-neutral-500">
      {children}
    </p>
  )
}

const buttonStyles = {
  plain: 'border border-neutral-300 bg-white',
  primary: 'bg-neutral-900 text-white',
  danger: 'bg-red-700 text-white',
}

// py-3 rather than py-2 throughout: this is used one-handed on a phone and a
// 44px target is the difference between tapping and aiming.
const buttonShape = 'rounded-lg px-4 py-3 text-sm font-medium disabled:opacity-60'

/**
 * The console's one button.
 *
 * Three kinds and a rule for each: `primary` is the one thing a screen is for
 * and appears once on it, `danger` is money leaving or something gone for good
 * and is always the second step of a confirmation (see ConfirmButton), and
 * everything else is `plain`. `label` is for a button whose face is an arrow:
 * a screen reader otherwise announces "left arrow" and nothing about what it does.
 */
export function Button({
  children,
  onClick,
  disabled,
  kind = 'plain',
  type = 'button',
  label,
  describedBy,
}: {
  children: ReactNode
  onClick?: () => void
  disabled?: boolean
  kind?: 'plain' | 'primary' | 'danger'
  type?: 'button' | 'submit'
  label?: string
  /** The id of a sentence a screen reader should read after the button's name. */
  describedBy?: string
}) {
  return (
    <button
      type={type}
      onClick={onClick}
      disabled={disabled}
      aria-label={label}
      aria-describedby={describedBy}
      title={label}
      className={`${buttonShape} ${buttonStyles[kind]}`}
    >
      {children}
    </button>
  )
}

/**
 * A Button that leaves the console: a mailto: or tel: address, which the
 * phone hands to its own mail or telephone app.
 */
export function ButtonAnchor({ href, children }: { href: string; children: ReactNode }) {
  return (
    <a href={href} className={`inline-block text-center ${buttonShape} ${buttonStyles.plain}`}>
      {children}
    </a>
  )
}

/**
 * A link that looks like a Button, for the buttons that go somewhere.
 *
 * These used to be a <Button> inside a <Link>, which is a button inside a link:
 * two stops for the Tab key, and markup a screen reader announces twice.
 */
export function ButtonLink({
  to,
  children,
  kind = 'plain',
}: {
  to: string
  children: ReactNode
  kind?: 'plain' | 'primary'
}) {
  return (
    <Link to={to} className={`inline-block text-center ${buttonShape} ${buttonStyles[kind]}`}>
      {children}
    </Link>
  )
}

/**
 * A destructive act, asked about once before it is done.
 *
 * The first press only asks; the red button is the second step, beside a way
 * back, with the consequence in a sentence under it. The pattern the booking
 * screen's cancel and the phones screen already used, so every irreversible
 * button in the console behaves the same way.
 */
export function ConfirmButton({
  children,
  confirm,
  consequence,
  working,
  workingLabel,
  onConfirm,
  keep = 'Keep it',
  disabled,
}: {
  children: ReactNode
  confirm: ReactNode
  consequence?: ReactNode
  working?: boolean
  workingLabel?: ReactNode
  onConfirm: () => void
  keep?: ReactNode
  disabled?: boolean
}) {
  const [asking, setAsking] = useState(false)
  const { root, press } = useConfirmFocus(asking)
  const consequenceId = useId()

  function ask(next: boolean) {
    press()
    setAsking(next)
  }

  if (!asking) {
    return (
      <div ref={root}>
        <Button onClick={() => ask(true)} disabled={disabled}>
          {children}
        </Button>
      </div>
    )
  }

  // The consequence is read with both buttons, since focus lands on one of
  // them and not on the sentence above.
  const described = consequence ? consequenceId : undefined
  return (
    <div ref={root} className="flex flex-col gap-2">
      {consequence && (
        <p id={consequenceId} className="text-sm text-neutral-600">
          {consequence}
        </p>
      )}
      <div className="flex flex-col gap-2 sm:flex-row">
        <Button kind="danger" onClick={onConfirm} disabled={working} describedBy={described}>
          {working ? (workingLabel ?? confirm) : confirm}
        </Button>
        <Button onClick={() => ask(false)} disabled={working} describedBy={described}>
          {keep}
        </Button>
      </div>
    </div>
  )
}

/**
 * One of a few mutually exclusive filters: a list's "New / Answered / Closed".
 *
 * Not Buttons. A filter styled as the primary button made two or three black
 * buttons on one screen, none of which did anything but narrow a list.
 */
export function Choices<T extends string>({
  value,
  options,
  onChange,
  label,
}: {
  value: T
  options: [T, string][]
  onChange: (value: T) => void
  label: string
}) {
  return (
    <div role="group" aria-label={label} className="flex flex-wrap gap-2">
      {options.map(([option, text]) => {
        const on = option === value
        return (
          <button
            key={option}
            type="button"
            aria-pressed={on}
            onClick={() => onChange(option)}
            className={`rounded-full border px-4 py-2 text-sm ${
              on
                ? 'border-neutral-900 bg-neutral-900/5 font-medium text-neutral-900'
                : 'border-neutral-300 bg-white text-neutral-600'
            }`}
          >
            {text}
          </button>
        )
      })}
    </div>
  )
}

export function Field({
  label,
  hint,
  children,
}: {
  label: string
  hint?: ReactNode
  children: ReactNode
}) {
  return (
    <label className="flex flex-col gap-1 text-sm">
      <span className="font-medium">{label}</span>
      {children}
      {hint && <span className="text-xs text-neutral-500">{hint}</span>}
    </label>
  )
}

/**
 * A form's fields, shut while what is in them is on its way to the inn.
 *
 * For a form that closes, or shows something worked out from it, when the
 * answer comes: a correction typed meanwhile would go with it, or stand under
 * a figure that was worked out without it. A form that stays open does not need
 * this, since useSaving notices the edit.
 */
export function Fields({ busy, children }: { busy: boolean; children: ReactNode }) {
  return (
    // contents, so the fields are still laid out by whatever they are in.
    <fieldset disabled={busy} className="contents">
      {children}
    </fieldset>
  )
}

// 16px on a phone: iOS zooms the page into any field smaller than that, and
// the owner is left pinching back out after every box (UX-11).
const inputClass = 'rounded-lg border border-neutral-300 px-3 py-3 text-base sm:text-sm'

/**
 * A text box, optionally with its unit printed inside it: `lead` before the
 * value ("$"), `trail` after it ("%", "nights").
 *
 * The unit is in the box rather than in the label so a price reads as a price
 * while it is being typed, the way it does everywhere it is shown.
 */
export function Input({
  lead,
  trail,
  ...props
}: React.InputHTMLAttributes<HTMLInputElement> & { lead?: string; trail?: string }) {
  if (!lead && !trail) {
    return <input {...props} className={`${inputClass} ${props.className ?? ''}`} />
  }

  return (
    <div className={`relative ${props.className ?? ''}`}>
      {lead && (
        <span className="pointer-events-none absolute inset-y-0 left-3 flex items-center text-base text-neutral-500 sm:text-sm">
          {lead}
        </span>
      )}
      <input
        {...props}
        className={`${inputClass} w-full ${lead ? 'pl-7' : ''} ${trail ? 'pr-20' : ''}`}
      />
      {trail && (
        <span className="pointer-events-none absolute inset-y-0 right-3 flex items-center text-base text-neutral-500 sm:text-sm">
          {trail}
        </span>
      )}
    </div>
  )
}

export function Textarea(props: React.TextareaHTMLAttributes<HTMLTextAreaElement>) {
  return <textarea {...props} className={`${inputClass} ${props.className ?? ''}`} />
}

export function Select(props: React.SelectHTMLAttributes<HTMLSelectElement>) {
  return <select {...props} className={`${inputClass} bg-white ${props.className ?? ''}`} />
}

/** Integer cents in, a string out, at the last possible moment. */
export function Money({ cents }: { cents: number }) {
  return <>{formatCents(cents)}</>
}

// The dollars-to-cents conversion lives in lib/money.ts, the only copy, and is
// re-exported for the screens that import it from here.
export { inputToCents } from '../../lib/money'

/**
 * A number the owner types as text: a price, a percentage.
 *
 * The box keeps exactly what was typed while it is being edited, and only the
 * parsed number goes up to the screen. It used to be the other way round — the
 * number re-formatted into the box on every keystroke — which made these boxes
 * impossible to type into: "150" stuck at "1.00", backspace on "200.00" put the
 * zeros straight back, and "8.5" in a percent box came out as 85 (audit UX-1).
 * Pasting a whole value worked, which is why it looked fine in a quick test.
 *
 * A change from outside — the screen loading, a row being reset — still
 * replaces the text, and leaving the box tidies it into its canonical form.
 */
export function NumberText({
  value,
  format,
  parse,
  onValue,
  onBlur,
  ...rest
}: Omit<React.InputHTMLAttributes<HTMLInputElement>, 'value' | 'onChange'> & {
  lead?: string
  trail?: string
  value: number
  format: (value: number) => string
  parse: (text: string) => number
  onValue: (value: number) => void
}) {
  const [text, setText] = useState(() => format(value))
  // The last number this box produced or was given. A value arriving that is
  // not this one came from outside, and only that is allowed to overwrite what
  // the owner is typing.
  const [held, setHeld] = useState(value)
  if (value !== held) {
    setHeld(value)
    if (parse(text) !== value) setText(format(value))
  }

  return (
    <Input
      inputMode="decimal"
      {...rest}
      value={text}
      onChange={(e) => {
        const next = parse(e.target.value)
        setText(e.target.value)
        setHeld(next)
        onValue(next)
      }}
      onBlur={(e) => {
        setText(format(value))
        onBlur?.(e)
      }}
    />
  )
}

/** Integer cents, typed as dollars. */
export function MoneyInput(
  props: Omit<React.ComponentProps<typeof NumberText>, 'value' | 'format' | 'parse' | 'onValue'> & {
    cents: number
    onCents: (cents: number) => void
  },
) {
  const { cents, onCents, ...rest } = props
  return (
    <NumberText
      lead="$"
      {...rest}
      value={cents}
      format={centsToInput}
      parse={inputToCents}
      onValue={onCents}
    />
  )
}

/**
 * A booking's status, in the same words and colours on every screen that shows
 * one — the list, the booking, a guest's file — and in the colours the calendar
 * draws them in: a hold is amber there and amber here.
 *
 * Words for the owner rather than the database's: "pending" is a guest who is
 * on the payment page right now, and "expired" is one who left it.
 */
export const statusWords: Record<BookingStatus, string> = {
  confirmed: 'Confirmed',
  pending: 'Held, not paid',
  cancelled: 'Cancelled',
  expired: 'Hold ran out',
}

const statusStyles: Record<BookingStatus, string> = {
  confirmed: 'bg-emerald-100 text-emerald-900',
  pending: 'bg-amber-100 text-amber-900',
  cancelled: 'bg-neutral-200 text-neutral-700',
  expired: 'bg-neutral-200 text-neutral-700',
}

export function StatusPill({ status }: { status: BookingStatus }) {
  return (
    <span
      className={`rounded px-2 py-0.5 text-xs font-medium whitespace-nowrap ${statusStyles[status]}`}
    >
      {statusWords[status]}
    </span>
  )
}

/**
 * The paid-against-total line every booking list carries.
 *
 * A refused charge is red and says so in words, not only in colour: an owner
 * scanning this on a phone in daylight is the person who has to notice it, and
 * ARCHITECTURE calls for it to be unmissable.
 *
 * "Paid of total" only means something for a stay that is going ahead. A
 * cancelled one owes nothing, so "$406.88 of $813.75" read as half a bill still
 * open; and a hold that was never paid has paid nothing *yet* rather than owing.
 */
function MoneyLine({ stay }: { stay: Stay }) {
  if (stay.status === 'cancelled' || stay.status === 'expired') {
    return (
      <p className="text-sm text-neutral-600">
        {stay.paidCents > 0 ? (
          <>
            <Money cents={stay.paidCents} /> was paid before it was cancelled
          </>
        ) : (
          'Nothing was paid'
        )}
      </p>
    )
  }

  if (stay.status === 'pending') {
    return (
      <p className="text-sm text-neutral-600">
        <Money cents={stay.totalCents} /> · not paid yet
      </p>
    )
  }

  return (
    <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-sm">
      <span className="text-neutral-600">
        <Money cents={stay.paidCents} /> paid of <Money cents={stay.totalCents} />
      </span>
      {stay.outstandingCents > 0 && (
        <span className="text-neutral-500">
          · <Money cents={stay.outstandingCents} /> outstanding
        </span>
      )}
      {stay.chargeFailed && (
        <span className="rounded bg-red-700 px-2 py-0.5 text-xs font-medium text-white">
          Card refused
        </span>
      )}
    </div>
  )
}

/**
 * One stay, as every list of stays shows it: Today's board, the bookings list.
 *
 * One card rather than one per screen, so a stay reads the same wherever the
 * owner meets it — name and code on top, the room, the dates, then the money.
 * `contact` adds the email and the telephone, which is what the morning board
 * is for; `status` adds the pill, which a list of confirmed stays only would
 * print seven times over.
 */
export function StayCard({
  stay,
  contact,
  status,
  children,
}: {
  stay: Stay
  contact?: boolean
  status?: boolean
  children?: ReactNode
}) {
  return (
    <Card tone={stay.chargeFailed ? 'alarm' : 'plain'}>
      <div className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1">
        <Link
          to={`/admin/bookings/${stay.code}`}
          className="min-w-0 font-medium underline underline-offset-2 decoration-neutral-300 hover:decoration-neutral-900"
        >
          {stay.guestName}
        </Link>
        <span className="flex items-center gap-2">
          {status && <StatusPill status={stay.status} />}
          <span className="font-mono text-xs text-neutral-500">{stay.code}</span>
        </span>
      </div>

      <p className="text-sm text-neutral-600">
        {stay.rooms || 'No room recorded'} · {stay.guests} {stay.guests === 1 ? 'guest' : 'guests'}
        <br />
        {formatStay(stay.checkin, stay.checkout)} ({stay.nights}{' '}
        {stay.nights === 1 ? 'night' : 'nights'})
      </p>

      <MoneyLine stay={stay} />

      {stay.balanceChargeOn &&
        stay.status === 'confirmed' &&
        !stay.chargeFailed &&
        stay.outstandingCents > 0 && (
          <p className="text-sm text-neutral-500">
            The balance comes off their card on {formatDay(stay.balanceChargeOn)} at noon.
          </p>
        )}

      {contact && (
        <div className="flex flex-wrap gap-x-4 gap-y-1 text-sm">
          <a href={`mailto:${stay.guestEmail}`} className="min-w-0 text-neutral-700 underline">
            {stay.guestEmail}
          </a>
          {stay.guestPhone && (
            <a href={`tel:${stay.guestPhone}`} className="text-neutral-700 underline">
              {stay.guestPhone}
            </a>
          )}
        </div>
      )}

      {children}
    </Card>
  )
}

/**
 * A 401 is the session having gone, not something to put in a red box.
 *
 * Every action in the console routes its failures through here so the gate
 * closes and asks for the passkey again — one answer, in one place, rather than
 * each of forty buttons deciding for itself.
 */
export function report(err: unknown, onSignedOut: () => void, setError: (e: Error | null) => void) {
  if (err instanceof ApiError && err.status === 401) {
    onSignedOut()
    return
  }
  setError(err instanceof Error ? err : new Error('Something went wrong.'))
}

/**
 * Whether the inn read this request and said no to it, so nothing was done and
 * asking the same again gets the same answer.
 *
 * Not so for an answer that was lost, or a server that fell over partway: the
 * thing may have been done, and the only safe second press is the same request.
 * Nor for "slow down" (429), which is about the asking.
 */
export function refused(err: unknown): boolean {
  return (
    err instanceof ApiError &&
    err.status >= 400 &&
    err.status < 500 &&
    err.status !== 401 &&
    err.status !== 429
  )
}

/**
 * A save button that reports what happened next to itself.
 *
 * Used by every editor here. `save` throws to report a failure, which is what
 * the API client already does, so a screen never has to invent a result type
 * for "it worked".
 *
 * An editor calls `clear` at every edit. One made while a save is on its way
 * was not in what was sent, so that save does not end in "Saved" over it.
 */
export function useSaving(onSignedOut: () => void) {
  const [working, setWorking] = useState(false)
  const [error, setError] = useState<Error | null>(null)
  const [saved, setSaved] = useState(false)
  const edits = useRef(0)

  async function run(save: () => Promise<unknown>) {
    setWorking(true)
    setError(null)
    setSaved(false)
    const sent = edits.current
    try {
      await save()
      setSaved(edits.current === sent)
    } catch (err) {
      report(err, onSignedOut, setError)
    } finally {
      setWorking(false)
    }
  }

  function clear() {
    edits.current += 1
    setSaved(false)
  }

  return { working, error, saved, run, clear }
}

/**
 * What happened to the last save, for putting directly above its button.
 *
 * Every editor here ends in a save button at the bottom of a long page, and an
 * answer printed at the top of that page was an answer the owner, on a phone,
 * never saw: the button just stopped saying "Saving…" (UX-12, which settled it
 * for the settings screen; this is the same rule for the rest).
 */
export function SaveOutcome({
  saving,
  saved,
}: {
  saving: { error: Error | null; saved: boolean }
  saved: ReactNode
}) {
  if (saving.error) return <ErrorNote error={saving.error} />
  if (saving.saved) return <Saved>{saved}</Saved>
  return null
}

export function Saved({ children }: { children: ReactNode }) {
  return (
    <p
      role="status"
      className="rounded-lg border border-emerald-200 bg-emerald-50 px-4 py-3 text-sm text-emerald-900"
    >
      {children}
    </p>
  )
}

/**
 * A note about how something works, for the places where the honest answer is a
 * sentence rather than a different button — the half-open block dates, the
 * manual booking that sends no email, the confirmed stays a rate change cannot
 * touch.
 */
export function Aside({ children }: { children: ReactNode }) {
  return (
    <p className="rounded-lg bg-neutral-100 px-4 py-3 text-sm text-neutral-700">{children}</p>
  )
}
