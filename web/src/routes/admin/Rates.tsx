import { useState } from 'react'

import {
  deleteSeason,
  fetchRates,
  previewSeason,
  rebuildRates,
  saveSeason,
  type RateBoard,
  type RateChange,
  type Season,
} from '../../lib/console'
import { addMonths, formatDate, formatSpan, today } from '../../lib/dates'
import { reaches } from '../../lib/seasons'
import { ErrorNote, Loading } from '../../components/Layout'
import { useConsole, useConsoleAsync } from './Console'
import {
  Aside,
  Button,
  Card,
  ConfirmButton,
  Empty,
  Field,
  Fields,
  Input,
  Money,
  MoneyInput,
  Saved,
  Screen,
  Section,
  report,
} from './ui'

/**
 * The rate editor (decision #21): seasons down, rooms across.
 *
 * The thing that makes this screen safe rather than frightening is the preview.
 * Saving a season regenerates the whole nightly calendar, and an owner who
 * cannot see what that will do will either not touch it or touch it once and
 * republish the wrong price across a summer. So the diff is computed by applying
 * the edit inside a transaction and rolling it back — the real resolution rule,
 * not an estimate — and shown before the publish button.
 */
export function Rates() {
  const board = useConsoleAsync(fetchRates, [])

  return (
    <Screen
      title="Rates"
      subtitle="The price of each room, season by season. Saving a season updates the price of every night it covers."
    >
      {board.loading && !board.data && <Loading what="the rate grid" />}
      {board.error && <ErrorNote error={board.error} />}
      {board.data && <Board board={board.data} onChanged={board.reload} />}
    </Screen>
  )
}

function Board({ board, onChanged }: { board: RateBoard; onChanged: () => void }) {
  const [editing, setEditing] = useState<Season | null>(null)
  // What the last save or delete did. The editor used to close and the list
  // came back looking the same, with nothing to say the new prices had gone
  // on the site (WALK-9).
  const [done, setDone] = useState<string | RateChange | null>(null)

  function edit(season: Season) {
    setDone(null)
    setEditing(season)
  }

  const horizonIsShort =
    !board.horizon || board.horizon < addMonths(today(), 6)

  return (
    <>
      {horizonIsShort && (
        <p className="rounded-lg border border-amber-300 bg-amber-50 px-4 py-3 text-sm text-amber-900">
          {board.horizon
            ? `Rooms only have prices up to ${formatDate(board.horizon)}.`
            : 'No nights have a price, so no room can be booked.'}{' '}
          Guests cannot book after that, and nothing warns them: the rooms just stop appearing in
          searches. Press “Rebuild the calendar”, and if this comes back, tell whoever looks after
          the website.
        </p>
      )}

      <Aside>
        A season’s dates are <strong>inclusive</strong>: the last night is a night somebody sleeps
        here, not a checkout. Where seasons overlap, the higher priority wins, which is how a
        holiday weekend sits inside a longer season.
      </Aside>

      {editing ? (
        <Editor
          board={board}
          season={editing}
          onDone={(what) => {
            setEditing(null)
            setDone(what)
            onChanged()
          }}
          onCancel={() => {
            setEditing(null)
            // The way out after a save or a delete whose answer was lost too,
            // and then it may well have happened.
            onChanged()
          }}
        />
      ) : (
        <>
          {/* At the top, not under six seasons: the one thing to do here was
              a long scroll away on a phone. */}
          <div className="flex flex-wrap gap-2">
            <Button kind="primary" onClick={() => edit(blank())}>
              New season
            </Button>
            <RebuildButton onDone={onChanged} />
          </div>

          {typeof done === 'string' && <Saved>{done}</Saved>}
          {done !== null && typeof done !== 'string' && (
            <div role="status">
              <Diff change={done} />
            </div>
          )}

          <Section title="Seasons">
            {board.seasons.length === 0 ? (
              <Empty>No seasons yet, so nothing has a price and nothing can be booked.</Empty>
            ) : (
              board.seasons.map((season) => (
                <Card key={season.id}>
                  <div className="flex flex-wrap items-baseline justify-between gap-2">
                    <span className="font-medium">{season.name}</span>
                    <span className="text-sm text-neutral-600">
                      {formatSpan(season.startsOn, season.endsOn)}
                    </span>
                  </div>

                  <p className="text-sm text-neutral-600">
                    {/* A season raises the house's minimum or changes nothing. */}
                    Minimum stay {Math.max(season.minStay ?? 0, board.defaultMinStay)} nights
                    {(season.minStay ?? 0) > board.defaultMinStay ? '' : ' (the house default)'} · priority {season.priority}
                  </p>

                  <div className="flex flex-wrap gap-x-4 gap-y-1 text-sm">
                    {board.rooms.map((room) => {
                      const cents = season.prices[String(room.id)]
                      return (
                        <span key={room.id} className="text-neutral-600">
                          {room.name}{' '}
                          {cents ? (
                            <span className="font-medium text-neutral-900">
                              <Money cents={cents} />
                            </span>
                          ) : (
                            <span className="text-neutral-400">-</span>
                          )}
                        </span>
                      )
                    })}
                  </div>

                  <Button onClick={() => edit(season)}>Edit</Button>
                </Card>
              ))
            )}
          </Section>

        </>
      )}
    </>
  )
}

function blank(): Season {
  return {
    id: 0,
    name: '',
    startsOn: today(),
    endsOn: addMonths(today(), 3),
    minStay: null,
    priority: 0,
    prices: {},
  }
}

function Editor({
  board,
  season,
  onDone,
  onCancel,
}: {
  board: RateBoard
  season: Season
  /**
   * Told what was done, in a sentence for the owner; or what the save changed,
   * when that was no night of the season itself.
   */
  onDone: (what: string | RateChange) => void
  onCancel: () => void
}) {
  const { refresh } = useConsole()

  const [draft, setDraft] = useState<Season>(season)
  const [change, setChange] = useState<RateChange | null>(null)
  const [working, setWorking] = useState(false)
  const [error, setError] = useState<Error | null>(null)

  function set<K extends keyof Season>(key: K, value: Season[K]) {
    setDraft((d) => ({ ...d, [key]: value }))
    // Any edit invalidates the diff on screen. Leaving a stale one up would be
    // the one failure this whole feature exists to prevent.
    setChange(null)
  }

  function price(roomId: number, cents: number) {
    setDraft((d) => {
      const prices = { ...d.prices }
      if (cents > 0) prices[String(roomId)] = cents
      else delete prices[String(roomId)]
      return { ...d, prices }
    })
    setChange(null)
  }

  async function run(action: () => Promise<RateChange>, then?: (result: RateChange) => void) {
    setWorking(true)
    setError(null)
    try {
      const result = await action()
      setChange(result)
      then?.(result)
    } catch (err) {
      report(err, refresh, setError)
    } finally {
      setWorking(false)
    }
  }

  return (
    <Card>
      {error && <ErrorNote error={error} />}

      <Fields busy={working}>
        <Field label="Name" hint="What you call it: Leaf Season, Thanksgiving, Mud Season.">
          <Input value={draft.name} onChange={(e) => set('name', e.target.value)} />
        </Field>

        <div className="grid gap-3 sm:grid-cols-2">
          <Field label="First night">
            <Input
              type="date"
              value={draft.startsOn}
              onChange={(e) => set('startsOn', e.target.value)}
            />
          </Field>
          <Field label="Last night" hint="A night somebody sleeps here, not the morning they leave.">
            <Input type="date" value={draft.endsOn} onChange={(e) => set('endsOn', e.target.value)} />
          </Field>
        </div>

        <div className="grid gap-3 sm:grid-cols-2">
          <Field
            label="Minimum stay"
            hint={`Leave it empty to use the house default of ${board.defaultMinStay} nights. A season can raise it, not lower it.`}
          >
            <Input
              type="number"
              min={1}
              value={draft.minStay ?? ''}
              onChange={(e) => set('minStay', e.target.value ? Number(e.target.value) : null)}
              placeholder={String(board.defaultMinStay)}
              trail="nights"
            />
          </Field>
          <Field label="Priority" hint="Where two seasons cover the same night, the higher number wins.">
            <Input
              type="number"
              value={draft.priority}
              onChange={(e) => set('priority', Number(e.target.value))}
            />
          </Field>
        </div>

        <Section
          title="Price per night"
          note="Leave a room empty and this season does not set its price; another season covering those nights does."
        >
          <div className="grid gap-3 sm:grid-cols-2">
            {board.rooms.map((room) => (
              <Field key={room.id} label={room.name}>
                <MoneyInput
                  cents={draft.prices[String(room.id)] ?? 0}
                  onCents={(cents) => price(room.id, cents)}
                  placeholder="-"
                />
              </Field>
            ))}
          </div>
        </Section>
      </Fields>

      {change && <Diff change={change} />}

      <div className="flex flex-wrap gap-2">
        <Button onClick={() => run(() => previewSeason(draft))} disabled={working}>
          {working ? 'Working…' : 'What would this change?'}
        </Button>
        <Button
          kind="primary"
          onClick={() =>
            run(
              () => saveSeason(draft),
              (result) =>
                onDone(
                  reaches(result, draft)
                    ? `${draft.name.trim() || 'The season'} is saved and its prices are on the site. ` +
                        'Stays already booked keep the prices they were booked at.'
                    : result,
                ),
            )
          }
          disabled={working}
        >
          Save and put on the site
        </Button>
        <Button onClick={onCancel} disabled={working}>
          Cancel
        </Button>
      </div>

      {draft.id !== 0 && (
        <DeleteSeason
          id={draft.id}
          name={draft.name}
          onDone={() => onDone(`${draft.name.trim() || 'The season'} is deleted.`)}
        />
      )}
    </Card>
  )
}

/**
 * The number that makes publishing safe.
 *
 * Nights gaining and losing a price are called out separately from the total,
 * because they are the two an owner most needs to see and a bare "142 nights
 * change" hides both: a night losing its price drops the room out of every
 * search with no error anywhere.
 */
function Diff({ change }: { change: RateChange }) {
  return (
    <div className="rounded-lg border border-neutral-300 bg-neutral-50 px-4 py-3 text-sm">
      {change.nights === 0 ? (
        <p>Nothing changes. The calendar already says exactly this.</p>
      ) : (
        <>
          <p className="font-medium">
            {change.nights} {change.nights === 1 ? 'night' : 'nights'} change across {change.rooms}{' '}
            {change.rooms === 1 ? 'room' : 'rooms'}
            {change.firstNight && (
              <>
                , {formatDate(change.firstNight)} to {formatDate(change.lastNight!)}
              </>
            )}
            .
          </p>
          {change.nightsGainingAPrice > 0 && (
            <p className="text-emerald-800">
              {change.nightsGainingAPrice} become sellable that were not priced before.
            </p>
          )}
          {change.nightsLosingTheirPrice > 0 && (
            <p className="text-red-800">
              {change.nightsLosingTheirPrice} lose their price and stop being sellable at all.
            </p>
          )}
        </>
      )}

      <p className="mt-2 text-neutral-600">
        {change.confirmedBookings === 0
          ? 'No confirmed stays fall in this range.'
          : `${change.confirmedBookings} confirmed ${
              change.confirmedBookings === 1 ? 'stay falls' : 'stays fall'
            } in this range and ${
              change.confirmedBookings === 1 ? 'is' : 'are'
            } not affected; every booking keeps the nightly prices and tax rate it was sold at.`}
      </p>
    </div>
  )
}

function DeleteSeason({ id, name, onDone }: { id: number; name: string; onDone: () => void }) {
  const { refresh } = useConsole()
  const [working, setWorking] = useState(false)
  const [error, setError] = useState<Error | null>(null)

  async function submit() {
    setWorking(true)
    setError(null)
    try {
      await deleteSeason(id)
      onDone()
    } catch (err) {
      report(err, refresh, setError)
      setWorking(false)
    }
  }

  return (
    <div className="flex flex-col gap-2 border-t border-neutral-200 pt-3">
      {error && <ErrorNote error={error} />}
      <ConfirmButton
        confirm={`Delete ${name || 'this season'}`}
        consequence="Any night only this season covers loses its price, and guests can no longer book it."
        working={working}
        workingLabel="Deleting…"
        onConfirm={submit}
      >
        Delete this season
      </ConfirmButton>
    </div>
  )
}

/**
 * The manual rebuild, here because the monthly job failing is invisible:
 * nothing breaks on the day it stops, the horizon just creeps closer.
 */
function RebuildButton({ onDone }: { onDone: () => void }) {
  const { refresh } = useConsole()
  const [working, setWorking] = useState(false)
  const [nights, setNights] = useState<number | null>(null)
  const [error, setError] = useState<Error | null>(null)

  async function submit() {
    setWorking(true)
    setError(null)
    try {
      const result = await rebuildRates()
      setNights(result.nights)
      onDone()
    } catch (err) {
      report(err, refresh, setError)
    } finally {
      setWorking(false)
    }
  }

  return (
    <>
      <Button onClick={submit} disabled={working}>
        {working ? 'Rebuilding…' : 'Rebuild the calendar'}
      </Button>
      {nights !== null && (
        <span className="self-center text-sm text-neutral-600">{nights} nights priced.</span>
      )}
      {error && <ErrorNote error={error} />}
    </>
  )
}
