import assert from 'node:assert/strict'
import { test } from 'node:test'

import { reaches } from '../src/lib/seasons.ts'

const weekend = { startsOn: '2027-10-08', endsOn: '2027-10-10' }

test('a save that changed the season’s own nights is on the site', () => {
  assert.equal(reaches({ nights: 21, firstNight: '2027-10-08', lastNight: '2027-10-10' }, weekend), true)
  assert.equal(reaches({ nights: 1, firstNight: '2027-10-10', lastNight: '2027-10-10' }, weekend), true)
  assert.equal(reaches({ nights: 900, firstNight: '2026-12-23', lastNight: '2028-12-23' }, weekend), true)
})

test('a season that another covers is not', () => {
  assert.equal(reaches({ nights: 0 }, weekend), false)
  // The days the calendar gained at its far end since it was last rebuilt.
  assert.equal(reaches({ nights: 35, firstNight: '2028-12-19', lastNight: '2028-12-23' }, weekend), false)
  // Moved off nights it did price, onto nights it does not.
  assert.equal(reaches({ nights: 14, firstNight: '2027-10-01', lastNight: '2027-10-07' }, weekend), false)
})
