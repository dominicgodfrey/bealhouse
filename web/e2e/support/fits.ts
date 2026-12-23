import type { Locator, Page } from '@playwright/test'

import type { visitors } from './screen'

/**
 * Whether a page fits the screen it is on: nothing past its edge, nothing over
 * anything else, and every button within reach of a finger.
 */

/** The screens people hold: the narrowest phone still sold, two common ones, and a tablet. */
export const SCREENS = [
  { width: 320, height: 568 },
  { width: 360, height: 640 },
  { width: 390, height: 844 },
  { width: 768, height: 1024 },
] as const

/** One state of one screen. */
export type State = {
  name: string
  path: () => string
  /** What the server is made to say, before the page is opened. */
  before?: (page: Page) => Promise<unknown>
  /** How the state is reached once the page is open. */
  then?: (page: Page) => Promise<unknown>
  /** The buttons this state is for. */
  action?: (page: Page) => Locator[]
  /** A panel meant to lie over the page. */
  over?: string
  /** The shortest an action may be. The console's are 44px too; its filters are less. */
  tall?: number
}

/**
 * Opens every state at one size and returns what is wrong with any of them, so
 * that one run says all there is to say. Set SHOTS to a directory to keep a
 * picture of each.
 */
export async function walk(
  open: (size: (typeof SCREENS)[number]) => ReturnType<ReturnType<typeof visitors>>,
  states: State[],
  size: (typeof SCREENS)[number],
): Promise<string[]> {
  const found: string[] = []
  for (const state of states) {
    const page = await open(size)
    page.setDefaultTimeout(10_000)
    const say = (faults: string[]) => found.push(...faults.map((f) => `${size.width}px ${state.name}: ${f}`))
    try {
      await state.before?.(page)
      await page.goto(state.path())
      await settle(page)
      await state.then?.(page)
      say(await faults(page, state.over))
      for (const control of state.action?.(page) ?? []) say(await reach(control, state.tall))
      if (process.env.SHOTS) {
        const file = `${size.width}-${state.name}`.replace(/[^a-z0-9]+/gi, '-')
        await page.screenshot({ path: `${process.env.SHOTS}/${file}.png`, fullPage: true })
      }
    } catch (err) {
      // A state that cannot be reached is a finding of its own, and must not
      // hide the ones after it.
      say([`could not be opened: ${(err as Error).message.split('\n').slice(0, 3).join(' ')}`])
    }
    await page.context().close()
  }
  return found
}

/**
 * What is wrong with how a page sits on its screen, one line for each fault:
 *
 * - anything that runs past the right-hand edge, outside a box that scrolls on
 *   its own (the calendar's grid, the row of tabs);
 * - two controls on top of each other;
 * - a control something else is painted over;
 * - a control cut off by the box it is in, or whose words do not fit in it.
 *
 * `over` is a panel that is meant to lie over the page, such as the home page's
 * calendar: what it covers is not a fault, and what is in it is still checked.
 */
export async function faults(page: Page, over?: string): Promise<string[]> {
  return page.evaluate((over) => {
    window.scrollTo(0, 0)
    const out: string[] = []
    const width = document.documentElement.clientWidth
    const height = window.innerHeight
    const panel = over ? document.querySelector(over) : null

    const name = (el: Element) => {
      const words = (el.getAttribute('aria-label') ?? el.textContent ?? '').trim().replace(/\s+/g, ' ')
      return `${el.tagName.toLowerCase()} “${words.slice(0, 50) || el.className.toString().slice(0, 50)}”`
    }
    // Words for a screen reader only, and things drawn for the eye only (the
    // home page's photographs, the honeypot), are not on the screen to judge.
    const unseen = (el: Element) => el.closest('.sr-only, [aria-hidden="true"]') !== null

    /** The boxes an element is inside that cut it off or scroll it. */
    const frames = (el: Element) => {
      const found: { el: Element; scrolls: boolean; box: DOMRect }[] = []
      for (let up = el.parentElement; up && up !== document.body; up = up.parentElement) {
        const { overflowX, overflowY } = getComputedStyle(up)
        const style = `${overflowX} ${overflowY}`
        if (/auto|scroll|hidden|clip/.test(style)) {
          found.push({ el: up, scrolls: /auto|scroll/.test(style), box: up.getBoundingClientRect() })
        }
      }
      return found
    }

    // Past the edge.
    for (const el of document.querySelectorAll('body *')) {
      if (out.length >= 5) break
      const box = el.getBoundingClientRect()
      if (box.width === 0 || box.right <= width + 0.5 || unseen(el)) continue
      if (frames(el).some((f) => f.scrolls && f.box.right <= width + 0.5)) continue
      out.push(`runs off the side to ${Math.round(box.right)}px: ${name(el)}`)
    }
    if (document.documentElement.scrollWidth > width && out.length === 0) {
      out.push(`the page is ${document.documentElement.scrollWidth}px wide`)
    }

    // The controls, as much of each as its own frames leave on the screen.
    const controls = [
      ...document.querySelectorAll<HTMLElement>(
        'button, select, textarea, input:not([type="hidden"]):not([type="file"]), a[class*="rounded"]',
      ),
    ]
      .filter((el) => !unseen(el) && getComputedStyle(el).visibility !== 'hidden')
      .map((el) => {
        const box = el.getBoundingClientRect()
        let { left, top, right, bottom } = box
        for (const f of frames(el)) {
          if (!f.scrolls) {
            // What a box inside this one already scrolls out of sight is not
            // cut off by this one.
            const cut = Math.max(f.box.left - left, right - f.box.right, f.box.top - top, bottom - f.box.bottom)
            if (cut > 1) out.push(`cut off by ${Math.round(cut)}px: ${name(el)}`)
          }
          left = Math.max(left, f.box.left)
          top = Math.max(top, f.box.top)
          right = Math.min(right, f.box.right)
          bottom = Math.min(bottom, f.box.bottom)
        }
        return { el, left, top, right, bottom, inPanel: panel?.contains(el) ?? false }
      })
      .filter((c) => c.right - c.left > 1 && c.bottom - c.top > 1)

    controls.forEach((a, i) => {
      for (const b of controls.slice(i + 1)) {
        if (a.inPanel !== b.inPanel || a.el.contains(b.el) || b.el.contains(a.el)) continue
        const x = Math.min(a.right, b.right) - Math.max(a.left, b.left)
        const y = Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top)
        if (x > 1 && y > 1) out.push(`${name(a.el)} and ${name(b.el)} overlap by ${Math.round(x)}×${Math.round(y)}px`)
      }

      // Painted over: whatever is at its middle is neither it nor in it. Only
      // what is on the screen now, since only that can be asked about.
      const x = (a.left + a.right) / 2
      const y = (a.top + a.bottom) / 2
      if (x > 0 && x < width && y > 0 && y < height) {
        const hit = document.elementFromPoint(x, y)
        const its = hit && (a.el.contains(hit) || hit.contains(a.el))
        if (!its && !(panel?.contains(hit) && !a.inPanel)) {
          out.push(`${name(a.el)} is under ${hit ? name(hit) : 'nothing at all'}`)
        }
      }

      // Its own words. quietLink hangs an invisible tap area off its side,
      // which counts as width without being any.
      const roomy = /after:absolute/.test(a.el.className.toString())
      if (/^(BUTTON|A)$/.test(a.el.tagName) && !roomy && a.el.clientWidth > 0 && a.el.scrollWidth > a.el.clientWidth + 1) {
        out.push(`words ${a.el.scrollWidth}px wide in ${a.el.clientWidth}px: ${name(a.el)}`)
      }
    })
    return out.slice(0, 12)
  }, over)
}

/**
 * Whether a finger can get to a control and hit it: it scrolls into view,
 * nothing is over it, it is ready to be pressed, and it is tall enough.
 *
 * A trial click does everything a click does but the click. A page that does
 * not scroll is judged as it stands: a script can scroll a box a finger cannot.
 */
export async function reach(control: Locator, tall = 44): Promise<string[]> {
  const what = String(control)
  try {
    await control.click({ trial: true, timeout: 5000 })
  } catch (err) {
    return [`cannot be pressed: ${what}: ${(err as Error).message.split('\n')[0]}`]
  }
  const box = await control.boundingBox()
  if (!box) return [`is not on the screen: ${what}`]
  const size = control.page().viewportSize()!
  const out: string[] = []
  if (box.height < tall - 0.5) out.push(`is ${Math.round(box.height)}px tall, under ${tall}: ${what}`)
  if (box.x < -0.5 || box.x + box.width > size.width + 0.5) out.push(`is partly off the side: ${what}`)
  return out
}

/** Until the page has drawn what it is going to draw. */
export async function settle(page: Page) {
  await page.waitForLoadState('networkidle')
  await page.waitForFunction(
    () => ![...document.querySelectorAll('[role="status"]')].some((el) => /^Loading\b/.test(el.textContent ?? '')),
  )
  await page.evaluate(() => document.fonts.ready.then(() => undefined))
}
