import { useRef, useState } from 'react'
import { useNavigate } from 'react-router'

import { createStay, fetchRates, type ManualBooking, type Settlement } from '../../lib/console'
import { addDays, followCheckin, isValidDate, nights, today } from '../../lib/dates'
import { ErrorNote } from '../../components/Layout'
import { useConsole, useConsoleAsync } from './Console'
import { Aside, Button, Card, Field, Fields, Input, Screen, Select, report } from './ui'

/**
 * The console's own bounds on a phone booking, the same numbers as
 * availability.MaxGuests and availability.OwnerMaxStayNights. The server
 * enforces them; these only let the form say so before "Book it".
 */
const MAX_GUESTS = 20
const MAX_NIGHTS = 365

/**
 * What is wrong with the form, in a sentence, or null when it can be sent.
 *
 * The same checks the server makes, run first so an ordinary slip — a check-out
 * left behind when check-in moved — is caught beside the button rather than as
 * a refusal from the server.
 */
function problem(form: ManualBooking): string | null {
  if (!form.roomSlug) return 'Choose a room.'
  if (!isValidDate(form.checkin) || !isValidDate(form.checkout)) return 'Enter both dates.'
  if (form.checkin < today()) return 'Check-in is in the past.'
  const stay = nights(form.checkin, form.checkout)
  if (stay < 1) return 'Check-out has to be at least the day after check-in.'
  if (stay > MAX_NIGHTS) return `A booking taken here can be at most ${MAX_NIGHTS} nights.`
  if (!Number.isInteger(form.guests) || form.guests < 1 || form.guests > MAX_GUESTS) {
    return `The number of guests has to be between 1 and ${MAX_GUESTS}.`
  }
  if (!form.name.trim()) return 'The booking needs a name.'
  if (!form.email.includes('@')) return 'The booking needs an email address.'
  if (form.phone.replace(/\D/g, '').length < 7) return 'The booking needs a phone number.'
  return null
}

/**
 * A reservation the owner took on the phone.
 *
 * It goes through the same `booking.Create` a guest does, with Manual set: the
 * same availability re-check, the same pricing from the same rate calendar, and
 * the same claim on the room through the exclusion constraint. An owner is
 * allowed to take a booking the website would not offer them — they are not
 * allowed to double-book a room, and the database is what enforces that rather
 * than this form.
 */
export function NewBooking() {
  const navigate = useNavigate()
  const { refresh } = useConsole()

  // The rate board is the cheapest way to get the room list, and this screen
  // needs nothing else from it.
  const rates = useConsoleAsync(fetchRates, [])

  const [form, setForm] = useState<ManualBooking>({
    roomSlug: '',
    checkin: addDays(today(), 1),
    checkout: addDays(today(), 3),
    guests: 2,
    name: '',
    email: '',
    phone: '',
    // The option that promises nothing, so an owner who does not read this
    // section has not silently invoiced somebody.
    payment: 'offline',
  })

  const [working, setWorking] = useState(false)
  const [error, setError] = useState<Error | null>(null)

  function set<K extends keyof typeof form>(key: K, value: (typeof form)[K]) {
    setForm((f) => ({ ...f, [key]: value }))
    setError(null)
  }

  /**
   * A new check-in that lands on or past check-out carries check-out with it,
   * keeping the length of stay. The form opens on two nights from tomorrow, so
   * without this every booking arriving more than a couple of days out was sent
   * with check-out before check-in unless the owner remembered to change both.
   *
   * Worked out from the stay as it was when the box was entered, because a
   * date box reports every date passed through on the way to the one meant.
   */
  const entered = useRef<{ checkin: string; checkout: string } | null>(null)

  function setCheckin(checkin: string) {
    const was = entered.current ?? form
    setError(null)
    setForm((f) =>
      isValidDate(checkin)
        ? { ...f, checkin, checkout: followCheckin(was, checkin) }
        : { ...f, checkin },
    )
  }

  const wrong = problem(form)
  const stay = isValidDate(form.checkin) && isValidDate(form.checkout) ? nights(form.checkin, form.checkout) : 0

  async function submit() {
    if (wrong) return
    setWorking(true)
    setError(null)
    try {
      const made = await createStay(form)
      // Straight to the card form when that is how it is being paid, because
      // the guest is still on the telephone waiting to read out a number.
      navigate(
        form.payment === 'card'
          ? `/admin/bookings/${made.code}/collect`
          : `/admin/bookings/${made.code}`,
      )
    } catch (err) {
      report(err, refresh, setError)
      setWorking(false)
    }
  }

  return (
    <Screen title="Take a booking" subtitle="For a reservation made on the phone or in person.">
      <Aside>
        The guest gets the same confirmation as a booking made on the site, with their link to view
        or cancel it, and you get your usual copy. Nothing is scheduled to charge them later, and
        they will still get the note on the morning they leave.
      </Aside>

      <Card>
        {rates.error && <ErrorNote error={rates.error} onAgain={rates.reload} />}

        <Fields busy={working}>
          <Field label="Room">
            <Select value={form.roomSlug} onChange={(e) => set('roomSlug', e.target.value)}>
              <option value="">Choose a room…</option>
              {rates.data?.rooms.map((room) => (
                <option key={room.slug} value={room.slug}>
                  {room.name}
                </option>
              ))}
            </Select>
          </Field>

          <div className="grid gap-3 sm:grid-cols-2">
            <Field label="Check-in">
              <Input
                type="date"
                min={today()}
                value={form.checkin}
                onFocus={() => {
                  // Only the first: moving between the month and the day inside
                  // the box can report focus again, with the date half typed.
                  entered.current ??= { checkin: form.checkin, checkout: form.checkout }
                }}
                onBlur={() => {
                  entered.current = null
                }}
                onChange={(e) => setCheckin(e.target.value)}
              />
            </Field>
            <Field label="Check-out" hint="Not a night, the morning they leave.">
              <Input
                type="date"
                min={isValidDate(form.checkin) ? addDays(form.checkin, 1) : undefined}
                value={form.checkout}
                onChange={(e) => set('checkout', e.target.value)}
              />
            </Field>
          </div>

          <div className="grid gap-3 sm:grid-cols-2">
            <Field label="Guests">
              <Input
                type="number"
                min={1}
                max={MAX_GUESTS}
                value={form.guests || ''}
                onChange={(e) => set('guests', Number(e.target.value))}
              />
            </Field>
          </div>

          <Field label="Name">
            <Input value={form.name} onChange={(e) => set('name', e.target.value)} />
          </Field>
          {/* Their confirmation goes here as soon as this is booked, with the
              link to view or cancel it. "If you send one" read as though that
              were a further step for the owner to take (WALK-6). */}
          <Field label="Email" hint="Their confirmation goes here straight away, with the link to view or cancel. It is also how they are recognised next time.">
            <Input
              type="email"
              value={form.email}
              onChange={(e) => set('email', e.target.value)}
            />
          </Field>
          {/* The server refuses a booking without one, website or console alike,
              so the hint is here rather than a surprise at "Book it". */}
          <Field label="Phone" hint="Required: every booking needs a number the inn can ring.">
            <Input type="tel" value={form.phone} onChange={(e) => set('phone', e.target.value)} />
          </Field>

          <Payment chosen={form.payment} onChoose={(payment) => set('payment', payment)} />
        </Fields>

        {/* Beside the button rather than at the top of the card, which on a
            phone is a screen away from where the owner just tapped. */}
        {error && <ErrorNote error={error} />}
        <p className="text-sm text-neutral-600">
          {wrong ?? `${stay} ${stay === 1 ? 'night' : 'nights'}.`}
        </p>

        <Button kind="primary" onClick={submit} disabled={working || wrong !== null}>
          {working ? 'Taking the room…' : 'Book it'}
        </Button>

        <p className="text-sm text-neutral-600">
          If the room is not actually free, this is refused, by the same check the website runs.
          The website's minimum stay, longest stay and booking-ahead limit do not apply here: a
          single night is fine, and so is a stay of a month or more.
        </p>
      </Card>
    </Screen>
  )
}

/**
 * How the money is going to arrive.
 *
 * Three, because there are three real answers and the owner knows which one
 * while the guest is still on the line. The stay is identical either way —
 * confirmed, room held — so this only decides what happens next, and the
 * descriptions say so rather than making it sound like a commitment.
 */
function Payment({
  chosen,
  onChoose,
}: {
  chosen: Settlement
  onChoose: (payment: Settlement) => void
}) {
  const options: { value: Settlement; label: string; hint: string }[] = [
    {
      value: 'offline',
      label: 'Settling some other way',
      hint: 'Cash, a cheque, a transfer, or an arrangement. The booking shows what is owed and nothing chases it.',
    },
    {
      value: 'link',
      label: 'Email them a link to pay',
      hint: 'They pay it themselves, whenever. The room is theirs regardless; nothing expires.',
    },
    {
      value: 'card',
      label: 'Take their card now',
      hint: 'They read the number out and you key it in on the next screen. It goes straight to Stripe.',
    },
  ]

  return (
    // The legend sits outside the shaded box: inside a padded fieldset a
    // browser draws it on the box's edge, out of line with every other label.
    <fieldset className="flex flex-col gap-1">
      <legend className="mb-1 text-sm font-medium">How are they paying?</legend>

      <div className="flex flex-col gap-3 rounded-lg bg-neutral-50 p-3">
        {options.map((option) => (
          <label key={option.value} className="flex gap-2 text-sm">
            <input
              type="radio"
              name="payment"
              checked={chosen === option.value}
              onChange={() => onChoose(option.value)}
              className="mt-1"
            />
            <span>
              <span className="font-medium">{option.label}</span>
              <br />
              <span className="text-neutral-600">{option.hint}</span>
            </span>
          </label>
        ))}
      </div>
    </fieldset>
  )
}
