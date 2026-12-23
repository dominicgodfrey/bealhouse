// The name a press of "Hold this room" is sent under: kept until an answer
// settles it, one per stay, and kept in memory where a browser refuses storage.
import './resolve.mjs'
import { test } from 'node:test'
import assert from 'node:assert/strict'

import type { RoomDetail } from '../src/lib/api.ts'
const { pressAnswered, pressFor, roomPressedFor } = await import('../src/lib/holdRequest.ts')

const stay = { checkin: '2027-06-01', checkout: '2027-06-03', guests: 2 }
const room = { slug: 'rose-chamber', available: true, quote: { totalCents: 32550 } } as RoomDetail

function storage() {
  const kept = new Map<string, string>()
  return {
    getItem: (k: string) => kept.get(k) ?? null,
    setItem: (k: string, v: string) => void kept.set(k, v),
    removeItem: (k: string) => void kept.delete(k),
  }
}

for (const [where, sessionStorage] of [['storage', storage()], ['memory', undefined]] as const) {
  const use = () => Object.assign(globalThis, { window: { sessionStorage } })

  test(`a press sent again before it is answered has the same name (${where})`, () => {
    use()
    const first = pressFor(room, stay)
    assert.match(first, /^[0-9a-f]{32}$/)
    assert.equal(pressFor(room, stay), first)
    assert.equal(roomPressedFor(room.slug, stay)?.quote.totalCents, 32550)
    pressAnswered(room.slug, stay)
  })

  test(`an answered press is over (${where})`, () => {
    use()
    const first = pressFor(room, stay)
    pressAnswered(room.slug, stay)
    assert.equal(roomPressedFor(room.slug, stay), null)
    assert.notEqual(pressFor(room, stay), first)
    pressAnswered(room.slug, stay)
  })

  test(`another room or another party is another press (${where})`, () => {
    use()
    const first = pressFor(room, stay)
    const other = { ...room, slug: 'blue-room' }
    const three = { ...stay, guests: 3 }
    assert.notEqual(pressFor(other, stay), first)
    assert.notEqual(pressFor(room, three), first)
    pressAnswered(other.slug, stay)
    pressAnswered(room.slug, three)
    pressAnswered(room.slug, stay)
  })
}
