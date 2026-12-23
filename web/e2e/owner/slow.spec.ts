import { expect, test, type Page } from '@playwright/test'
import { Client } from 'pg'

import { paidStay, type Paid } from '../support/booked'
import { ALL, Complaints, LATE, late, strike, together, wait, wrong } from '../support/faults'
import { databaseURL, openConsole } from '../support/owner'
import { visitors } from '../support/screen'
import { stayFor } from '../support/window'

/**
 * The console's money and its bookings on a bad connection: what the other
 * slow.spec.ts asks of a guest's pages, asked of the owner's. Whatever happens
 * to the one request, and however many times it is pressed after, a refund goes
 * once, a stay is cancelled once and a caller is booked once, and the screen
 * never says otherwise.
 */

// The list is complete the first time, and each entry is made fresh.
test.describe.configure({ retries: 0 })

const PHONE = { width: 390, height: 844 }
const visit = visitors(99)

let owner: Awaited<ReturnType<typeof openConsole>>
let db: Client

test.beforeAll(async () => {
  owner = await openConsole()
  db = new Client({ connectionString: databaseURL() })
  await db.connect()
})

test.afterAll(async () => {
  await owner?.close()
  await db?.end()
})

async function count(sql: string, values: unknown[]): Promise<number> {
  const { rows } = await db.query<{ n: string }>(sql, values)
  return Number(rows[0].n)
}

/**
 * Refunds sent or waiting to be sent for a booking. Looked at for a moment
 * longer when it is not the one there should be, since the job that sends one
 * records it and leaves the queue in two steps.
 */
async function refunds(code: string): Promise<number> {
  let sent = 0
  for (let look = 0; look < 10; look++) {
    if (look > 0) await wait(300)
    sent = await count(
      `SELECT (SELECT count(*) FROM payments p JOIN bookings b ON b.id = p.booking_id
                WHERE b.code = $1 AND p.kind = 'refund')
            + (SELECT count(*) FROM jobs WHERE kind = 'payment.refund' AND payload::text LIKE '%' || $1 || '%') AS n`,
      [code],
    )
    if (sent === 1) break
  }
  return sent
}

const alert = (page: Page) => page.locator('main').getByRole('alert').first()

test('the owner’s cancel and refund happen once and are told as they are', async ({ browser, baseURL, playwright }) => {
  test.setTimeout(300_000)
  const heard = new Complaints()
  const open = async (paid: Paid) => {
    const page = await visit(browser, baseURL!, PHONE, owner)
    page.setDefaultTimeout(8000)
    return { page, path: `/admin/bookings/${paid.code}` }
  }

  for (const [i, fault] of ALL.entries()) {
    // Giving some back. Its success is an answer with nothing in it, so an
    // empty one is not a fault the page could tell.
    if (fault.name !== 'an empty 200') {
      const where = `refund, ${fault.name}`
      const paid = await paidStay(playwright, baseURL!, 7, `10.99.253.${i + 1}`)
      const { page, path } = await open(paid)
      try {
        await strike(page, 'POST', `/api/admin/bookings/${paid.code}/refund`, fault)
        await page.goto(path)
        await page.getByLabel('How much?').fill('10')
        await page.getByRole('button', { name: 'Send this back' }).click()
        await page.getByRole('button', { name: 'Yes, send it back' }).click()
        const queued = page.getByText(/queued to go back to the guest/)
        if (fault === late) {
          await expect(page.getByRole('button', { name: 'Sending…' })).toBeDisabled()
          await expect(queued).toBeVisible({ timeout: LATE + 5000 })
        } else {
          await queued.or(alert(page)).first().waitFor()
          for (const w of await wrong(page)) heard.add(w, where)
          if ((await queued.isVisible()) && (await refunds(paid.code)) === 0) heard.add('untrue: says it was sent', where)
          if (!(await queued.isVisible())) {
            await page.getByRole('button', { name: 'Try again' }).click()
            await queued.waitFor()
          }
        }
      } catch (err) {
        heard.add(`stopped: ${(err as Error).message.split('\n')[0]}`, where)
      } finally {
        await page.context().close()
      }
      const sent = await refunds(paid.code)
      if (sent !== 1) heard.add(`refunded ${sent} times`, where)
    }

    // Cancelling.
    {
      const where = `owner’s cancel, ${fault.name}`
      const paid = await paidStay(playwright, baseURL!, 7, `10.99.254.${i + 1}`)
      const { page, path } = await open(paid)
      try {
        await strike(page, 'POST', `/api/admin/bookings/${paid.code}/cancel`, fault)
        await page.goto(path)
        const ask = page.getByRole('button', { name: 'Cancel this stay', exact: true })
        const yes = page.getByRole('button', { name: 'Yes, cancel this stay' })
        const badge = page.locator('main header').getByText('Cancelled', { exact: true })
        await ask.click()
        await yes.click()
        if (fault === late) {
          await expect(page.getByRole('button', { name: 'Cancelling…' })).toBeDisabled()
          await expect(badge).toBeVisible({ timeout: LATE + 5000 })
        } else {
          await badge.or(alert(page)).first().waitFor()
          await page.waitForTimeout(500)
          for (const w of await wrong(page)) heard.add(w, where)
          const cancelled = (await count(`SELECT count(*) AS n FROM bookings WHERE code = $1 AND status = 'cancelled'`, [paid.code])) === 1
          if (!cancelled && (await page.getByText(/^Cancelled\. The room is back on sale/).isVisible())) {
            heard.add('untrue: says it is cancelled', where)
          }
          if (cancelled && !(await badge.isVisible())) heard.add('cancelled, and the screen does not say so', where)
          if (!cancelled) {
            await ask.click()
            await yes.click()
            await badge.waitFor()
          }
        }
      } catch (err) {
        heard.add(`stopped: ${(err as Error).message.split('\n')[0]}`, where)
      } finally {
        await page.context().close()
      }
      const sent = await refunds(paid.code)
      if (sent !== 1) heard.add(`refunded ${sent} times`, where)
    }
  }
  expect(heard.list()).toEqual([])
})

test('a phone booking is taken once, whatever happens to the request', async ({ browser, baseURL }) => {
  test.setTimeout(180_000)
  const heard = new Complaints()
  const stay = stayFor(2, 2)
  await db.query('DELETE FROM bookings WHERE checkin = $1', [stay.checkin])
  await together(ALL.map((fault, i) => ({ fault, i })), async ({ fault, i }) => {
    const where = `phone booking, ${fault.name}`
    const email = `phone${i}@example.test`
    const page = await visit(browser, baseURL!, PHONE, owner)
    page.setDefaultTimeout(8000)
    try {
      await strike(page, 'POST', '/api/admin/bookings', fault)
      await page.goto('/admin/bookings/new')
      await page.getByLabel(/^Room/).selectOption({ index: i + 1 })
      await page.getByLabel(/^Check-in/).fill(stay.checkin)
      await page.getByLabel(/^Check-out/).fill(stay.checkout)
      await page.getByLabel(/^Name/).fill('E2E Telephone')
      await page.getByLabel(/^Email/).first().fill(email)
      await page.getByLabel(/^Phone/).fill('603 555 0106')
      await page.getByRole('button', { name: 'Book it' }).click()

      const made = page.getByRole('heading', { level: 1, name: 'E2E Telephone' })
      if (fault === late) {
        await expect(page.getByRole('button', { name: 'Taking the room…' })).toBeDisabled()
        await expect(made).toBeVisible({ timeout: LATE + 5000 })
      } else {
        await made.or(alert(page)).first().waitFor()
        for (const w of await wrong(page)) heard.add(w, where)
        if (!(await made.isVisible())) {
          await page.getByRole('button', { name: 'Book it' }).click()
          // Taken now, or told by name whose the room is: their own caller's.
          await made.or(page.getByText(/booked by E2E Telephone/)).first().waitFor()
        }
      }
    } catch (err) {
      heard.add(`stopped: ${(err as Error).message.split('\n')[0]}`, where)
    } finally {
      await page.context().close()
    }
    const taken = await count(
      `SELECT count(*) AS n FROM bookings b JOIN guests g ON g.id = b.guest_id WHERE b.checkin = $1 AND g.email = $2`,
      [stay.checkin, email],
    )
    if (taken !== 1) heard.add(`booked ${taken} times`, where)
  })
  await db.query('DELETE FROM bookings WHERE checkin = $1', [stay.checkin])
  expect(heard.list()).toEqual([])
})
