// Unit tests for the web's money and date conversions, run by Node itself
// (node --experimental-strip-types --test unit/), so they need no test
// framework installed. They cover the conversions an owner's typing goes
// through before it becomes money on the wire.
import { test } from 'node:test'
import assert from 'node:assert/strict'

import { centsToInput, inputToCents, percentToRate, rateToPercent } from '../src/lib/money.ts'
import { addMonths } from '../src/lib/dates.ts'

test('dollars typed into a box become cents', () => {
  assert.equal(inputToCents('150'), 15000)
  assert.equal(inputToCents('150.5'), 15050)
  assert.equal(inputToCents('$1,234.56'), 123456)
  assert.equal(inputToCents('0.01'), 1)
  assert.equal(inputToCents(''), 0)
  assert.equal(inputToCents('abc'), 0)
})

test('a minus sign never turns into a positive amount', () => {
  // "-50" used to become $50.00: the opposite of what was typed.
  assert.equal(inputToCents('-50'), 0)
  assert.equal(inputToCents('$-50.00'), 0)
})

test('cents round-trip through the box', () => {
  for (const cents of [1, 99, 100, 12345, 999999]) {
    assert.equal(inputToCents(centsToInput(cents)), cents)
  }
  assert.equal(centsToInput(0), '')
})

test('a percentage typed into a box becomes hundred-thousandths', () => {
  // 8.5% once saved as 85% (audit UX-1); a *100 slip here would save 0.85%.
  assert.equal(percentToRate('8.5'), 8500)
  assert.equal(percentToRate('3'), 3000)
  assert.equal(percentToRate('0.25'), 250)
  assert.equal(percentToRate('-3'), 0)
  assert.equal(rateToPercent(8500), '8.5')
  for (const rate of [0, 250, 3000, 8500, 25000]) {
    assert.equal(percentToRate(rateToPercent(rate)), rate)
  }
})

test('months add the way the server adds them, held to the end of a short month', () => {
  assert.equal(addMonths('2026-11-30', 3), '2027-02-28')
  assert.equal(addMonths('2027-11-30', 3), '2028-02-29')
  assert.equal(addMonths('2026-08-31', 1), '2026-09-30')
  assert.equal(addMonths('2026-12-01', 1), '2027-01-01')
  assert.equal(addMonths('2026-03-31', -1), '2026-02-28')
  assert.equal(addMonths('2026-06-15', 6), '2026-12-15')
})
