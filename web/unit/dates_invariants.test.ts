// What must always be true of the dates on the screen and of what the picker
// lets a guest choose, over whole calendars and over every small one.
//
// Compared with a second account of the same rules written here, where a day is
// a number and the inn's clock is worked out from the daylight saving rule. The
// Go half (internal/invariants/dates) holds the server to the same account and
// then the two to each other.
import { test, mock } from 'node:test'
import assert from 'node:assert/strict'

import './resolve.mjs'

const { addDays, addMonths, monthGrid, nights, today } = await import('../src/lib/dates.ts')
const { indexSpans, lastMonthOffered } = await import('../src/lib/spans.ts')

const deep = Boolean(process.env.INVARIANTS_DEEP)
const DAY = 86_400_000

const leap = (y: number) => (y % 4 === 0 && y % 100 !== 0) || y % 400 === 0
const long = (y: number, m: number) => [31, leap(y) ? 29 : 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31][m - 1]

/** Every day of five years as text, counted out one at a time. */
type Day = { text: string; y: number; m: number; d: number; n: number }
const days: Day[] = []
{
  let n = 20454 // 1 January 2026, in days since 1 January 1970, a Thursday
  for (let y = 2026; y <= 2032; y++)
    for (let m = 1; m <= 12; m++)
      for (let d = 1; d <= long(y, m); d++, n++)
        days.push({ text: `${y}-${String(m).padStart(2, '0')}-${String(d).padStart(2, '0')}`, y, m, d, n })
}
const five = days.filter((x) => x.y <= 2030)

/** Hours the inn is behind UTC at the first instant of a day. */
function behindAtMidnight(day: Day): number {
  const sunday = (m: number, nth: number) => {
    const first = days.find((x) => x.y === day.y && x.m === m && x.d === 1)!
    return first.n + ((7 - ((first.n + 4) % 7)) % 7) + 7 * (nth - 1)
  }
  return day.n > sunday(3, 2) && day.n <= sunday(11, 1) ? 4 : 5
}

test('the count the other tests are held to is the calendar', () => {
  assert.equal(new Date(days[0].n * DAY).toISOString().slice(0, 10), '2026-01-01')
  assert.equal(new Date(days.at(-1)!.n * DAY).toISOString().slice(0, 10), '2032-12-31')
})

test('days on, nights between and months on are the calendar’s, every day of five years', () => {
  for (let i = 0; i < five.length; i++) {
    for (const n of [1, 2, 7, 8, 31, 365]) {
      assert.equal(addDays(days[i].text, n), days[i + n].text)
      assert.equal(addDays(days[i + n].text, -n), days[i].text)
      assert.equal(nights(days[i].text, days[i + n].text), n)
    }
    for (let n = 1; n <= 13; n++) {
      const m = days[i].m + n
      const y = days[i].y + Math.floor((m - 1) / 12)
      const month = ((m - 1) % 12) + 1
      const want = `${y}-${String(month).padStart(2, '0')}-${String(Math.min(days[i].d, long(y, month))).padStart(2, '0')}`
      assert.equal(addMonths(days[i].text, n), want)
    }
  }
})

test('a month on the screen has each of its days once, under its own weekday', () => {
  for (const first of five.filter((x) => x.d === 1)) {
    const cells = monthGrid(first.text)
    const shown = cells.filter((c) => c !== null)
    assert.deepEqual(shown, days.filter((x) => x.y === first.y && x.m === first.m).map((x) => x.text))
    cells.forEach((c, i) => {
      if (c !== null) assert.equal(i % 7, (days.find((x) => x.text === c)!.n + 4) % 7)
    })
  }
})

test('today turns over at midnight at the inn, wherever the browser is', () => {
  const home = process.env.TZ
  mock.timers.enable({ apis: ['Date'], now: 0 })
  try {
    for (const zone of ['America/New_York', 'America/Los_Angeles', 'Europe/London', 'Asia/Tokyo', 'Pacific/Kiritimati']) {
      process.env.TZ = zone
      for (let i = 1; i < five.length; i++) {
        const midnight = five[i].n * DAY + behindAtMidnight(five[i]) * 3_600_000
        mock.timers.setTime(midnight - 1)
        assert.equal(today(), five[i - 1].text, `${zone}, just before ${five[i].text}`)
        mock.timers.setTime(midnight)
        assert.equal(today(), five[i].text, `${zone}, as ${five[i].text} begins`)
      }
    }
  } finally {
    mock.timers.reset()
    if (home === undefined) delete process.env.TZ
    else process.env.TZ = home
  }
})

/** A room as the nights it has free: the minimum stay of each, or 0 for a night that is not. */
type Room = number[]

function calendarOf(rooms: Room[], first: number, maxStayNights: number, last: number) {
  return {
    from: days[first].text,
    to: days[first + rooms[0].length].text,
    guests: 1,
    maxStayNights,
    lastArrival: days[last].text,
    rooms: rooms.map((room, r) => {
      const spans: { start: string; minStays: number[] }[] = []
      room.forEach((min, i) => {
        if (min === 0) return
        if (i === 0 || room[i - 1] === 0) spans.push({ start: days[first + i].text, minStays: [] })
        spans.at(-1)!.minStays.push(min)
      })
      return { slug: `room-${r}`, spans }
    }),
  }
}

/** The rules, said plainly: is this stay on sale in this room? */
function sold(room: Room, from: number, to: number, most: number, last: number): boolean {
  return from <= last && to - from >= room[from] && to - from <= most && room.slice(from, to).every((min) => min > 0)
}

function check(rooms: Room[], first: number, most: number, last: number) {
  const index = indexSpans(calendarOf(rooms, first, most, first + last))
  const n = rooms[0].length
  for (let from = 0; from < n; from++) {
    const leaving = index.departures(days[first + from].text)
    for (let to = from + 1; to <= n; to++) {
      const want = rooms.some((room) => sold(room, from, to, most, last))
      const offered = index.arrivals.has(days[first + from].text) && leaving.has(days[first + to].text)
      const why = () => `${JSON.stringify(rooms)}, longest ${most}, last arrival night ${last}: nights ${from} to ${to}`
      assert.ok(offered === want, `${why()} offered ${offered}, on sale ${want}`)
    }
    assert.ok(!leaving.has(days[first + from].text), 'a stay of no nights')
    assert.ok(
      leaving.size > 0 || !index.arrivals.has(days[first + from].text),
      `${JSON.stringify(rooms)}, longest ${most}: night ${from} can be arrived on and never left`,
    )
  }
}

const everyRoom = (n: number, kinds: number): Room[] =>
  Array.from({ length: kinds ** n }, (_, i) => Array.from({ length: n }, (_, k) => Math.floor(i / kinds ** k) % kinds))

// 27 October 2027: six nights that cross into November.
const start = days.findIndex((x) => x.text === '2027-10-27')

test('the picker offers a stay exactly when one room has all of it: every room of a few nights', () => {
  const n = deep ? 8 : 6
  for (const room of everyRoom(n, 4)) check([room], start, 31, n)
  for (const room of everyRoom(n - 1, 4))
    for (let most = 2; most < n; most++) for (let last = 0; last < n - 1; last++) check([room], start, most, last)
})

test('the picker never joins two rooms into a stay neither can give: every pair of rooms', () => {
  const rooms = everyRoom(deep ? 4 : 3, 4)
  for (const a of rooms) for (const b of rooms) check([a, b], start, 31, 9)
})

// Offered by the calendar's days, and reached by its arrows. The settings let
// guests book from one to twelve months ahead.
test('the picker’s last month has the end of the last stay on sale, and no month is after it for nothing', () => {
  for (const day of five) {
    const index = days.indexOf(day)
    for (let ahead = 1; ahead <= 12; ahead++) {
      const last = days.findIndex((x) => x.text === addMonths(day.text, ahead))
      const calendar = { from: day.text, to: day.text, guests: 1, rooms: [], maxStayNights: 31, lastArrival: days[last].text }
      const leaves = days[last + 31]
      const month = lastMonthOffered(calendar, day.text)
      const year = days.find((x) => x.d === 1 && (x.y - day.y) * 12 + x.m - day.m === 11 && x.n > days[index].n - 31)!
      const ends = days.find((x) => x.y === leaves.y && x.m === leaves.m && x.d === 1)!
      assert.equal(month, (ends.n > year.n ? ends : year).text, `${day.text}, ${ahead} months ahead`)
    }
  }
})
