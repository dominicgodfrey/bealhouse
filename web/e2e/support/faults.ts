import type { Page, Route } from '@playwright/test'

import { at } from './screen'

/**
 * The ways one request goes wrong, each made to happen once, for the specs
 * that walk the site and the console on a bad connection.
 */

export const LATE = 10_000

export type Struck = { arrived: number }
export type Fault = {
  name: string
  hit: (route: Route, arrived: () => void) => Promise<void>
}

export const wait = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms))

export const late: Fault = {
  name: '10 s late',
  hit: async (route, arrived) => {
    await wait(LATE)
    arrived()
    await route.fallback()
  },
}
export const lostBefore: Fault = {
  name: 'lost before the server',
  hit: (route) => route.abort('connectionreset'),
}
export const lostAfter: Fault = {
  name: 'lost after the server',
  hit: async (route, arrived) => {
    arrived()
    await route.fetch()
    await route.abort('connectionreset')
  },
}
export const answered: Fault[] = [
  {
    name: 'a 500',
    hit: (route) => route.fulfill({ status: 500, json: { error: 'something went wrong' } }),
  },
  {
    name: 'a 502 page of HTML',
    hit: (route) =>
      route.fulfill({
        status: 502,
        contentType: 'text/html',
        body: '<html><head><title>502 Bad Gateway</title></head><body><h1>Bad Gateway</h1></body></html>',
      }),
  },
  {
    name: 'a 429',
    hit: (route) =>
      route.fulfill({
        status: 429,
        headers: { 'Retry-After': '1' },
        json: { error: 'too many requests; please slow down and try again shortly' },
      }),
  },
  { name: 'an empty 200', hit: (route) => route.fulfill({ status: 200, body: '' }) },
]

/** Those that never reach the server, and then the one that does. */
export const REFUSED = [lostBefore, ...answered]
export const ALL = [late, ...REFUSED, lostAfter]

/**
 * Has `fault` happen to the first request for an address, and lets every later
 * one through. Counts the ones the server got.
 */
export async function strike(page: Page, method: string, path: string, fault: Fault): Promise<Struck> {
  const struck: Struck = { arrived: 0 }
  let spent = false
  await page.route(at(path), async (route) => {
    if (route.request().method() !== method) return route.fallback()
    if (spent) {
      struck.arrived += 1
      return route.fallback()
    }
    spent = true
    // The page may have been closed while this one was being held.
    await fault.hit(route, () => (struck.arrived += 1)).catch(() => {})
  })
  return struck
}

/** Complaints, with the places each was heard. */
export class Complaints {
  private heard = new Map<string, string[]>()

  add(complaint: string, where: string) {
    this.heard.set(complaint, [...(this.heard.get(complaint) ?? []), where])
  }

  list(): string[] {
    return [...this.heard].map(([complaint, where]) => `${complaint} — ${where.join('; ')}`)
  }
}

/** Words that come from the machinery, which nobody should be shown. */
const MACHINE =
  /Failed to fetch|Load failed|NetworkError|network error|\bJSON\b|Unexpected (token|end)|Cannot read|\bundefined\b|\bnull\b|TypeError|\[object|Request failed \(\d+\)/

/** What is wrong with a page whatever it is a page of. */
export async function wrong(page: Page): Promise<string[]> {
  const text = (await page.locator('#root').innerText()).trim()
  const out: string[] = []
  if (text.length < 15) out.push(`the page is blank${text ? ` (“${text}”)` : ''}`)
  const machine = text.match(MACHINE)
  if (machine) {
    const line = text.split('\n').find((l) => l.includes(machine[0])) ?? machine[0]
    out.push(`says “${line.trim().slice(0, 100)}”`)
  }
  return out
}

/** Runs `work` over `items`, a few at a time, so ten seconds is waited for once. */
export async function together<T>(items: T[], work: (item: T) => Promise<void>, lanes = 6) {
  const queue = [...items]
  await Promise.all(
    Array.from({ length: lanes }, async () => {
      for (let item = queue.shift(); item !== undefined; item = queue.shift()) await work(item)
    }),
  )
}
