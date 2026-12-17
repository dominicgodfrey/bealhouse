import { useEffect, useState } from 'react'

import { fetchSettings, saveSettings, type Settings } from '../../lib/console'
import { useAsync } from '../../lib/useAsync'
import { ErrorNote, Loading } from '../../components/Layout'
import { useConsole } from './Console'
import {
  Aside,
  Button,
  Card,
  Field,
  Input,
  NumberText,
  SaveOutcome,
  Screen,
  Section,
  Textarea,
  useSaving,
} from './ui'

/** As far ahead as the date picker reaches; console.MaxAdvanceMonths on the server. */
const MAX_ADVANCE_MONTHS = 12

/**
 * The numbers the whole system runs on.
 *
 * Two of them are rates, and they cross the wire pre-scaled to
 * hundred-thousandths — matching pricing.Rate on the server — so a percentage
 * never becomes a float on the way to or from the database. The conversion to
 * something a person types happens here and nowhere else.
 *
 * Changing any of these is safe for stays already sold: every booking snapshots
 * its tax rate and its nightly prices when it is made, so nothing on this screen
 * can re-price a confirmed stay.
 */
export function SettingsScreen() {
  const { refresh } = useConsole()
  const loaded = useAsync(fetchSettings, [])
  const saving = useSaving(refresh)

  const [draft, setDraft] = useState<Settings | null>(null)

  useEffect(() => {
    if (loaded.data) setDraft(loaded.data)
  }, [loaded.data])

  function set<K extends keyof Settings>(key: K, value: Settings[K]) {
    setDraft((d) => (d ? { ...d, [key]: value } : d))
    saving.clear()
  }

  return (
    <Screen title="Settings" subtitle="The house rules the website applies to every booking.">
      {loaded.loading && !loaded.data && <Loading what="settings" />}
      {loaded.error && <ErrorNote error={loaded.error} />}

      {draft && (
        <>
          <Section title="Stays">
            <Card>
              <div className="grid gap-3 sm:grid-cols-2">
                <Field
                  label="Shortest stay"
                  hint="A season can raise this; nothing lowers it."
                >
                  <Input
                    type="number"
                    min={1}
                    trail="nights"
                    value={draft.defaultMinStay}
                    onChange={(e) => set('defaultMinStay', Number(e.target.value))}
                  />
                </Field>
                <Field
                  label="Longest stay"
                  hint="For anything longer, the website asks guests to get in touch with you instead."
                >
                  <Input
                    type="number"
                    min={1}
                    trail="nights"
                    value={draft.maxStayNights}
                    onChange={(e) => set('maxStayNights', Number(e.target.value))}
                  />
                </Field>
                <Field
                  label="Guests can book ahead"
                  hint={`How far ahead a guest can arrive when booking online, up to ${MAX_ADVANCE_MONTHS} months. Bookings you take yourself are not limited.`}
                >
                  <Input
                    type="number"
                    min={1}
                    max={MAX_ADVANCE_MONTHS}
                    trail="months"
                    value={draft.maxAdvanceMonths}
                    onChange={(e) => set('maxAdvanceMonths', Number(e.target.value))}
                  />
                </Field>
              </div>

              <div className="grid gap-3 sm:grid-cols-2">
                <Field label="Check-in from">
                  <Input
                    type="time"
                    value={draft.checkinTime}
                    onChange={(e) => set('checkinTime', e.target.value)}
                  />
                </Field>
                <Field label="Check-out by" hint="The departure-morning email quotes this.">
                  <Input
                    type="time"
                    value={draft.checkoutTime}
                    onChange={(e) => set('checkoutTime', e.target.value)}
                  />
                </Field>
              </div>
            </Card>
          </Section>

          <Section title="Money">
            <Card>
              <div className="grid gap-3 sm:grid-cols-2">
                <Field
                  label="Tax rate"
                  hint="NH Meals & Rooms, 0 to 25. Every booking keeps the rate in force when it was made."
                >
                  <NumberText
                    trail="%"
                    value={draft.taxRateScaled}
                    format={percent}
                    parse={scaled}
                    onValue={(value) => set('taxRateScaled', value)}
                  />
                </Field>
                <Field
                  label="Kept back from refunds"
                  hint="The card fee the inn pays on each payment and does not get back. Every refund keeps at least this much, so a cancellation never leaves the inn out of pocket."
                >
                  <NumberText
                    trail="%"
                    value={draft.refundProcessingRateScaled}
                    format={percent}
                    parse={scaled}
                    onValue={(value) => set('refundProcessingRateScaled', value)}
                  />
                </Field>
              </div>
            </Card>
          </Section>

          <Section title="Checkout">
            <Card>
              <div className="grid gap-3 sm:grid-cols-2">
                <Field
                  label="Hold a room while a guest pays"
                  hint="Too short and a slow card loses the room; too long and a guest who gave up keeps it off sale."
                >
                  <Input
                    type="number"
                    min={1}
                    trail="minutes"
                    value={draft.holdTtlMinutes}
                    onChange={(e) => set('holdTtlMinutes', Number(e.target.value))}
                  />
                </Field>
                <Field
                  label="Extra time to finish paying"
                  hint="How long a payment already under way is left to finish. A guest going through their bank's security check can take longer than the hold."
                >
                  <Input
                    type="number"
                    min={1}
                    trail="minutes"
                    value={draft.paymentGraceMinutes}
                    onChange={(e) => set('paymentGraceMinutes', Number(e.target.value))}
                  />
                </Field>
              </div>
            </Card>
          </Section>

          <Section title="Accessibility notice">
            <Card>
              <Aside>
                Shown with every search. Every room here requires stairs, and a guest with mobility
                needs must not find that out on arrival; this sentence is the only place the site
                says so.
              </Aside>
              <Field label="What it says">
                <Textarea
                  rows={4}
                  value={draft.accessibilityNotice}
                  onChange={(e) => set('accessibilityNotice', e.target.value)}
                />
              </Field>
            </Card>
          </Section>

          {/* Beside the button, not at the top: the button is a long scroll
              down, and the answer belongs where the owner is looking (UX-12). */}
          <Button
            kind="primary"
            onClick={() => saving.run(() => saveSettings(draft))}
            disabled={saving.working}
          >
            {saving.working ? 'Saving…' : 'Save settings'}
          </Button>
          <SaveOutcome saving={saving} saved="Saved. The website uses these from now on." />
        </>
      )}
    </Screen>
  )
}

/**
 * Hundred-thousandths to a percentage and back.
 *
 * 8500 is 8.5%. The scaled integer is what crosses the wire and what the
 * database stores; the percentage exists only inside these two functions and the
 * box between them.
 */
function percent(scaledRate: number): string {
  return String(scaledRate / 1000)
}

function scaled(value: string): number {
  const parsed = Number.parseFloat(value.replace(/[^0-9.]/g, ''))
  return Number.isFinite(parsed) ? Math.round(parsed * 1000) : 0
}
