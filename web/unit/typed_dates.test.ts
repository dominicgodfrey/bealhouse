import assert from 'node:assert/strict'
import { test } from 'node:test'

import { followCheckin } from '../src/lib/dates.ts'

// The console's booking form works check-out out from the stay as it was when
// the check-in box was entered. What a date box reports on the way to a date
// is written out here key by key, since `fill` in a browser test sets the
// whole date at once.

const was = { checkin: '2026-12-23', checkout: '2026-12-25' }

function typed(reports: string[], from = was): string {
  return reports.map((checkin) => followCheckin(from, checkin)).at(-1)!
}

test('a check-in typed a digit at a time keeps the length of the stay', () => {
  assert.equal(typed(['2026-12-03', '2026-12-30']), '2027-01-01')
  assert.equal(
    typed(['2026-01-23', '2026-01-01', '2026-01-15', '0002-01-15', '0020-01-15', '0202-01-15', '2027-01-15']),
    '2027-01-17',
  )
  assert.equal(typed(['2026-11-23', '2026-11-05'], { checkin: '2026-10-22', checkout: '2026-10-24' }), '2026-11-07')
})

test('a check-out still after the new check-in stays where the owner put it', () => {
  assert.equal(typed(['2026-12-24']), '2026-12-25')
  assert.equal(typed(['2026-12-01', '2026-12-10'], { checkin: '2026-12-23', checkout: '2027-01-05' }), '2027-01-05')
})

test('with no stay to keep, check-out is the morning after', () => {
  assert.equal(followCheckin({ checkin: '2026-12-23', checkout: '' }, '2027-03-01'), '2027-03-02')
  assert.equal(followCheckin({ checkin: '2026-12-25', checkout: '2026-12-24' }, '2027-03-01'), '2027-03-02')
  assert.equal(followCheckin({ checkin: '', checkout: '2026-12-24' }, '2027-03-01'), '2027-03-02')
})
