// What the website makes of the calendars and dates it is handed, for the Go
// invariants (internal/invariants/dates) to compare with the server's answers.
//
// Reads one JSON document on stdin and writes one on stdout. Nothing in here
// decides anything: it only calls the modules the pages call.
import { mock } from 'node:test'
import './resolve.mjs'

const { addDays, addMonths, nights, today } = await import('../src/lib/dates.ts')
const { indexSpans } = await import('../src/lib/spans.ts')

let raw = ''
for await (const chunk of process.stdin) raw += chunk
const asked = JSON.parse(raw)

/** Every stay the picker lets a guest choose: an arrival it offers, then a departure it offers. */
function choices(calendar) {
  const index = indexSpans(calendar)
  const out = []
  for (const checkin of [...index.arrivals].sort()) {
    for (const checkout of [...index.departures(checkin)].sort()) {
      if (index.covers(checkin, checkout)) out.push(`${checkin} ${checkout}`)
      else out.push(`${checkin} ${checkout} offered and not covered`)
    }
  }
  return out
}

const answers = { choices: (asked.calendars ?? []).map(choices), days: [], months: [], todays: [] }

for (const { from, count } of asked.days ?? []) {
  const to = addDays(from, count)
  answers.days.push(`${to} ${nights(from, to)}`)
}
for (const { from, count } of asked.months ?? []) answers.months.push(addMonths(from, count))

if (asked.instants) {
  mock.timers.enable({ apis: ['Date'], now: 0 })
  for (const ms of asked.instants) {
    mock.timers.setTime(ms)
    answers.todays.push(today())
  }
}

process.stdout.write(JSON.stringify(answers))
