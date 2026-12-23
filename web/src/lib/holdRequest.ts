/**
 * The name of a press of "Hold this room" that has not been answered yet.
 *
 * The server can hold the room and its answer still be lost: a phone that
 * locked, a train in a tunnel. The guest presses again, and the server has to
 * know it as the same press, or it finds the room taken by the guest's own hold.
 * So the name is written down before the request goes, and kept until an answer
 * settles what became of it.
 *
 * With it, the room as the page showed it. A reload after the lost answer reads
 * a room that is off sale and has no price, and the form needs one to be shown
 * again. Nothing the guest typed is kept.
 *
 * In this tab's session storage, and in memory for a browser that refuses it.
 */
import type { RoomDetail, Stay } from './api'
import { newRequestId } from './requestId'
import { session } from './storage'

type Unanswered = { id: string; room: RoomDetail }

const inMemory = new Map<string, Unanswered>()

/** The party is in it: the same room for three is a different booking. */
function key(slug: string, stay: Stay): string {
  return `bh-press:${slug}:${stay.checkin}:${stay.checkout}:${stay.guests}`
}

function unanswered(slug: string, stay: Stay): Unanswered | null {
  const k = key(slug, stay)
  const stored = session.get(k)
  if (stored) {
    try {
      return JSON.parse(stored) as Unanswered
    } catch {
      // Not something this page wrote.
    }
  }
  return inMemory.get(k) ?? null
}

/** The name to send with this press: the last one's, unless it was answered. */
export function pressFor(room: RoomDetail, stay: Stay): string {
  const before = unanswered(room.slug, stay)
  if (before) return before.id
  const press = { id: newRequestId(), room }
  inMemory.set(key(room.slug, stay), press)
  session.set(key(room.slug, stay), JSON.stringify(press))
  return press.id
}

/** The room as it was shown when a press went unanswered, or null if none did. */
export function roomPressedFor(slug: string, stay: Stay): RoomDetail | null {
  return unanswered(slug, stay)?.room ?? null
}

/** The server said what became of it: the room is held, or it is not. */
export function pressAnswered(slug: string, stay: Stay) {
  inMemory.delete(key(slug, stay))
  session.remove(key(slug, stay))
}
