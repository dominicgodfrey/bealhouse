import type { Booking, Quote } from '../lib/api'
import { addDays, formatLong, formatShort } from '../lib/dates'
import { formatCents } from '../lib/money'

type Props = {
  quote: Quote
  nightlyCents: number[]
  checkin: string
  /**
   * Shown on the hold and manage pages, where what happens next is the whole
   * point. Only for a stay still going ahead.
   */
  payment?: Pick<Booking, 'status' | 'chargeNowCents' | 'balanceChargeOn' | 'paidCents' | 'balanceRefused'>
}

/**
 * What the stay costs, itemised: the nights, the tax, and how the total splits
 * between the deposit and the balance.
 */
export function PriceBreakdown({ quote, nightlyCents, checkin, payment }: Props) {
  const flat = nightlyCents.every((cents) => cents === nightlyCents[0])

  // tabular-nums: these are columns of money, and Karla's default figures are
  // proportional, so the totals did not line up under the lines above them.
  return (
    <div className="flex flex-col gap-2 text-sm tabular-nums">
      <Row
        label={
          flat && nightlyCents.length > 0
            ? `${formatCents(nightlyCents[0])} × ${quote.nights} ${quote.nights === 1 ? 'night' : 'nights'}`
            : `${quote.nights} nights`
        }
        value={formatCents(quote.roomSubtotalCents)}
      />

      {!flat && (
        <ul className="ml-4 flex flex-col gap-1 text-xs text-neutral-500">
          {nightlyCents.map((cents, i) => (
            <li key={i} className="flex justify-between">
              <span>{nightLabel(checkin, i)}</span>
              <span>{formatCents(cents)}</span>
            </li>
          ))}
        </ul>
      )}

      {/*
        The rate is on the line, and it is the quote's own rather than a
        constant here: a booking carries the rate it was charged at, so a guest
        reading their hold or their manage page after a rate change still sees
        the figure the tax was actually computed with.
      */}
      <Row label={`NH Meals & Rooms tax (${quote.taxRatePercent}%)`} value={formatCents(quote.taxCents)} />

      <div className="mt-1 border-t border-sienna-line pt-2">
        <Row label="Total" value={formatCents(quote.totalCents)} strong />
      </div>

      {payment && (
        <div className="mt-2 flex flex-col gap-2 rounded-lg bg-white/60 p-3">
          {payment.status === 'pending' ? (
            <>
              <Row label="Due at booking" value={formatCents(payment.chargeNowCents)} strong />
              {payment.balanceChargeOn ? (
                <p className="text-sm text-neutral-600">
                  The remaining {formatCents(quote.totalCents - payment.chargeNowCents)} will be
                  charged automatically to the same credit card at 12pm Eastern time on{' '}
                  {formatLong(payment.balanceChargeOn)}, seven days before you arrive.
                </p>
              ) : (
                <p className="text-sm text-neutral-600">
                  Your stay begins soon, so it is paid in full at booking rather than split.
                </p>
              )}
            </>
          ) : (
            <PaidSoFar totalCents={quote.totalCents} payment={payment} />
          )}
        </div>
      )}
    </div>
  )
}

/**
 * A booked stay's money as it stands: what has been paid, and how the rest
 * arrives, if any is left.
 *
 * Read from what has actually happened rather than from the split agreed at
 * booking. A stay booked by telephone has paid nothing, a balance the card
 * refused is not coming off it, and one already taken is not coming again; each
 * says so in the words of the email the guest was sent about it.
 */
function PaidSoFar({
  totalCents,
  payment,
}: {
  totalCents: number
  payment: NonNullable<Props['payment']>
}) {
  const owed = Math.max(totalCents - payment.paidCents, 0)

  let sentence: string
  if (owed === 0) {
    sentence = 'Your stay is paid in full. There is nothing further to pay.'
  } else if (payment.balanceChargeOn) {
    sentence =
      `The remaining ${formatCents(owed)} will be charged automatically to the same credit ` +
      `card at 12pm Eastern time on ${formatLong(payment.balanceChargeOn)}, seven days before ` +
      'you arrive.'
  } else if (payment.balanceRefused) {
    sentence =
      `We tried to take the remaining ${formatCents(owed)} for your stay and the card was ` +
      'declined. Your room is still yours. Reply to any of our emails or give us a ring and ' +
      'we will take the balance over the telephone, or on arrival if you would rather. If we ' +
      'have emailed you a link to pay, you can use that instead.'
  } else {
    sentence =
      `${payment.paidCents > 0 ? 'The balance' : 'The total'} of ${formatCents(owed)} is ` +
      'still to pay. If we have emailed you a link to pay, you can use that; otherwise we ' +
      'will be in touch about it, and paying over the telephone or on arrival is no trouble ' +
      'at all.'
  }

  return (
    <>
      {payment.paidCents > 0 && (
        <Row
          label={owed > 0 ? 'Paid so far' : 'Paid'}
          value={formatCents(payment.paidCents)}
          strong
        />
      )}
      <p className="text-sm text-neutral-600">{sentence}</p>
    </>
  )
}

function Row({ label, value, strong }: { label: string; value: string; strong?: boolean }) {
  return (
    <div className={`flex justify-between ${strong ? 'font-medium' : 'text-neutral-600'}`}>
      <span>{label}</span>
      <span className={strong ? '' : 'text-neutral-900'}>{value}</span>
    </div>
  )
}

function nightLabel(checkin: string, offset: number): string {
  return formatShort(addDays(checkin, offset))
}
