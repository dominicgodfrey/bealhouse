// Money is integer cents on the wire, as it is everywhere else in this system.
// It becomes a string here, at the last possible moment, and never becomes a
// number with a decimal point on the way.

const dollars = new Intl.NumberFormat('en-US', {
  style: 'currency',
  currency: 'USD',
})

const wholeDollars = new Intl.NumberFormat('en-US', {
  style: 'currency',
  currency: 'USD',
  minimumFractionDigits: 0,
  maximumFractionDigits: 0,
})

/** '$1,234.56' */
export function formatCents(cents: number): string {
  return dollars.format(cents / 100)
}

/**
 * '$1,235', for prices that happen to be round.
 *
 * Falls back to the exact figure when there are cents to show, so a total is
 * never quietly rounded in front of the person paying it.
 */
export function formatCentsShort(cents: number): string {
  return cents % 100 === 0 ? wholeDollars.format(cents / 100) : formatCents(cents)
}

// The conversions between what the owner types and what crosses the wire.
// They live here, with no imports, so they are the only copy and so the unit
// tests in web/unit/ can run them directly under Node.

/**
 * Dollars typed into a box, as cents. An empty or unreadable box is zero, which
 * every price in this schema treats as "no price". A minus sign is not stripped
 * into a positive amount ("-50" used to become $50.00, the opposite of what was
 * typed); it reads as zero too, and the form's own checks stop it.
 */
export function inputToCents(value: string): number {
  if (value.includes('-')) return 0
  const parsed = Number.parseFloat(value.replace(/[^0-9.]/g, ''))
  return Number.isFinite(parsed) ? Math.round(parsed * 100) : 0
}

/** Cents as an editable dollars field: '' for zero, otherwise '12.50'. */
export function centsToInput(cents: number): string {
  return cents === 0 ? '' : (cents / 100).toFixed(2)
}

/**
 * Hundred-thousandths to a percentage and back.
 *
 * 8500 is 8.5%. The scaled integer is what crosses the wire and what the
 * database stores; the percentage exists only inside these two functions and the
 * box between them. "8.5" typed into a percent box once saved as 85% (audit
 * UX-1), which is why these two have tests of their own.
 */
export function rateToPercent(scaledRate: number): string {
  return String(scaledRate / 1000)
}

export function percentToRate(value: string): number {
  if (value.includes('-')) return 0
  const parsed = Number.parseFloat(value.replace(/[^0-9.]/g, ''))
  return Number.isFinite(parsed) ? Math.round(parsed * 1000) : 0
}
