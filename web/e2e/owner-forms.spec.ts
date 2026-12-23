import { expect, test, type Browser, type Page } from '@playwright/test'

import type { RateChange } from '../src/lib/console'
import { detail, rateBoard } from './support/answers'
import { openConsole } from './support/owner'
import { fakeStripe } from './support/stripe'

/**
 * The console's forms when something happens in the middle: an answer that is
 * late or never comes, an edit made while a save is on its way, a session or a
 * day that ends under an open screen.
 *
 * Most answers here are given by a route, so nothing is saved and the moment in
 * between lasts as long as the test needs.
 */

let owner: Awaited<ReturnType<typeof openConsole>>

test.beforeAll(async () => {
  owner = await openConsole()
})

test.afterAll(async () => {
  await owner?.close()
})

let visitor = 0

async function consolePage(browser: Browser, baseURL: string): Promise<Page> {
  visitor += 1
  const context = await browser.newContext({
    baseURL,
    // Its own address to the rate limiter, as a11y.spec.ts does.
    extraHTTPHeaders: { 'X-Forwarded-For': `10.95.0.${(visitor % 250) + 1}` },
    locale: 'en-US',
    timezoneId: 'America/New_York',
  })
  await owner.signIn(context, baseURL)
  return context.newPage()
}

/** Holds a route's answer until told to let it go. */
function held() {
  let release!: () => void
  const released = new Promise<void>((resolve) => (release = resolve))
  return { released, release }
}

/**
 * An editor that saves its list whole must not be able to save a list it never
 * had. While the nearby places are on their way, or after they failed to
 * arrive, one press of "Save the list" would leave the public page with none.
 */
test('the nearby list cannot be saved before it has loaded', async ({ browser, baseURL }) => {
  const page = await consolePage(browser, baseURL!)
  const answer = held()
  let working = false
  const saved: { name: string }[][] = []
  const places = ['Franconia Notch', 'Chutters'].map((name) => ({
    name,
    distance: '15 minutes away',
    description: '',
    url: '',
  }))
  await page.route('**/api/admin/attractions', async (route) => {
    if (route.request().method() === 'PUT') {
      saved.push(route.request().postDataJSON())
      return route.fulfill({ status: 204, body: '' })
    }
    if (working) return route.fulfill({ json: places })
    await answer.released
    return route.fulfill({ status: 500, json: { error: 'something went wrong' } })
  })

  await page.goto('/admin/pages')
  const save = page.getByRole('button', { name: 'Save the list' })
  const add = page.getByRole('button', { name: 'Add a place' })

  await expect(page.getByText('Loading the list')).toBeVisible()
  await expect(save).toHaveCount(0)
  await expect(add).toHaveCount(0)

  answer.release()
  await expect(page.getByRole('alert')).toBeVisible()
  await expect(save).toHaveCount(0)
  await expect(add).toHaveCount(0)

  // With the list there, it is edited and saved as ever.
  working = true
  await page.reload()
  await add.click()
  await page.getByLabel('Name', { exact: true }).last().fill('The new bakery')
  await save.click()
  await expect(page.getByText('Saved. The local area page shows it now.')).toBeVisible()
  expect(saved.map((list) => list.map((p) => p.name))).toEqual([
    ['Franconia Notch', 'Chutters', 'The new bakery'],
  ])
  await page.context().close()
})

/**
 * Two owners, one refund each. The server refuses the second because what is
 * left has changed, and the screen kept the old figure: it went on offering "At
 * most $434.00" and sent it again on every press, so no refund of any size could
 * be made until the page was reloaded, which nothing said to do.
 */
test('a refund refused as out of date can be sent at the new figure', async ({ browser, baseURL }) => {
  const page = await consolePage(browser, baseURL!)
  let left = 43400
  await page.route('**/api/admin/bookings/BH-E2EAAA', (route) =>
    route.fulfill({ json: detail({ refundableCents: left }) }),
  )
  const sent: string[] = []
  await page.route('**/api/admin/bookings/BH-E2EAAA/refund', (route) => {
    // The rule RefundAsShown keeps.
    const asked = route.request().postDataJSON() as {
      amountCents: number
      requestId: string
      refundableCents: number
    }
    if (asked.refundableCents !== left) {
      return route.fulfill({
        status: 400,
        json: { error: `only $${(left / 100).toFixed(2)} is left to refund on this booking` },
      })
    }
    sent.push(asked.requestId)
    left -= asked.amountCents
    return route.fulfill({ status: 202, body: '' })
  })

  await page.goto('/admin/bookings/BH-E2EAAA')
  await expect(page.getByText(/At most \$434\.00/)).toBeVisible()
  await page.getByLabel('How much?').fill('50')
  await page.getByRole('button', { name: 'Send this back' }).click()

  // The other phone, meanwhile.
  left = 33400
  await page.getByRole('button', { name: 'Yes, send it back' }).click()
  await expect(page.getByRole('alert')).toBeVisible()
  await expect(page.getByText(/At most \$334\.00/)).toBeVisible()

  // Asked for afresh, at the figure now on the screen.
  await page.getByRole('button', { name: 'Send this back' }).click()
  await page.getByRole('button', { name: 'Yes, send it back' }).click()
  await expect(page.getByText(/queued to go back to the guest/)).toBeVisible()
  expect(sent).toHaveLength(1)
  await page.context().close()
})

/** And after a lost answer the same request goes again, by the same name. */
test('a refund whose answer was lost is sent again as the same one', async ({ browser, baseURL }) => {
  const page = await consolePage(browser, baseURL!)
  await page.route('**/api/admin/bookings/BH-E2EAAA', (route) => route.fulfill({ json: detail() }))
  const sent: string[] = []
  await page.route('**/api/admin/bookings/BH-E2EAAA/refund', (route) => {
    sent.push((route.request().postDataJSON() as { requestId: string }).requestId)
    return sent.length === 1 ? route.abort('connectionreset') : route.fulfill({ status: 202, body: '' })
  })

  await page.goto('/admin/bookings/BH-E2EAAA')
  await page.getByLabel('How much?').fill('50')
  await page.getByRole('button', { name: 'Send this back' }).click()
  await page.getByRole('button', { name: 'Yes, send it back' }).click()
  await page.getByRole('button', { name: 'Try again' }).click()
  await expect(page.getByText(/queued to go back to the guest/)).toBeVisible()
  expect(sent).toHaveLength(2)
  expect(sent[1]).toBe(sent[0])
  await page.context().close()
})

/**
 * Check-out follows check-in when check-in moves past it, keeping the length of
 * the stay. A date box reports a date at every digit typed into it, though, so
 * "30" arrives as the 3rd and then the 30th, and the length kept was the one
 * from the 3rd: two nights became five, or twenty-two, or a check-out in the
 * year 3851, on a form whose button books the room and emails the guest.
 *
 * Typed a key at a time, because `fill` sets the whole date at once and passes.
 */
test('typing the check-in keeps the length of the stay', async ({ browser, baseURL }) => {
  const page = await consolePage(browser, baseURL!)
  // The form opens on tomorrow for two nights: October 6th to the 8th.
  await page.clock.setFixedTime(new Date('2026-10-05T16:00:00Z'))
  await page.goto('/admin/bookings/new')

  const checkin = page.getByLabel('Check-in')
  const checkout = page.getByLabel('Check-out')
  await expect(checkin).toHaveValue('2026-10-06')
  await expect(checkout).toHaveValue('2026-10-08')

  // Over the day alone: from the month, one Tab along.
  await checkin.focus()
  await page.keyboard.press('Tab')
  await page.keyboard.type('30')
  await page.getByLabel('Name', { exact: true }).focus()
  await expect(checkin).toHaveValue('2026-10-30')
  await expect(checkout).toHaveValue('2026-11-01')

  // The whole date, into next year.
  await checkin.focus()
  await page.keyboard.type('01152027')
  await page.getByLabel('Name', { exact: true }).focus()
  await expect(checkin).toHaveValue('2027-01-15')
  await expect(checkout).toHaveValue('2027-01-17')

  // A check-out the owner has set for themselves, and still after the new
  // check-in, stays where they put it.
  await checkout.fill('2027-01-22')
  await checkin.focus()
  await page.keyboard.press('Tab')
  await page.keyboard.type('16')
  await page.getByLabel('Name', { exact: true }).focus()
  await expect(checkin).toHaveValue('2027-01-16')
  await expect(checkout).toHaveValue('2027-01-22')
  await page.context().close()
})

/**
 * A card charged over the telephone whose answer was lost: the owner presses
 * again and Stripe refuses, because the payment has already gone through. It was
 * shown as the card being refused, over "nothing has been taken", with the guest
 * on the line reaching for another card.
 */
test('a card already charged is not reported as refused', async ({ browser, baseURL }) => {
  const page = await consolePage(browser, baseURL!)
  await fakeStripe(page, {
    form: 'ready',
    paymentStatus: 'succeeded',
    confirm: {
      error: {
        type: 'invalid_request_error',
        code: 'payment_intent_unexpected_state',
        message: 'You cannot confirm this PaymentIntent because it has already succeeded.',
        payment_intent: { id: 'pi_e2e', status: 'succeeded' },
      },
    },
  })
  await page.route('**/api/admin/bookings/BH-E2EAAA/collect', (route) =>
    route.fulfill({
      json: {
        code: 'BH-E2EAAA',
        clientSecret: 'pi_e2e_secret_e2e',
        publishableKey: 'pk_test_e2e',
        amountCents: 43400,
        devPayment: false,
      },
    }),
  )
  await page.route('**/api/admin/bookings/BH-E2EAAA', (route) => route.fulfill({ json: detail() }))

  await page.goto('/admin/bookings/BH-E2EAAA/collect')
  await page.getByRole('button', { name: 'Charge this card' }).click()
  await expect(page.getByText(/taken on the card and recorded/)).toBeVisible()
  await expect(page.getByRole('alert')).toHaveCount(0)
  await expect(page).toHaveURL(/\/admin\/bookings\/BH-E2EAAA$/)
  await page.context().close()
})

/**
 * A new season that a higher-priority one covers changes no night's price, and
 * the server says so. The screen dropped that answer and told the owner "its
 * prices are on the site" while guests went on paying the other season's.
 */
test('a season that changes no night is not said to be on the site', async ({ browser, baseURL }) => {
  const page = await consolePage(browser, baseURL!)
  await page.route('**/api/admin/rates', (route) => route.fulfill({ json: rateBoard(20000) }))
  await page.route('**/api/admin/rates/seasons', (route) =>
    route.fulfill({
      json: {
        nights: 0,
        rooms: 0,
        nightsGainingAPrice: 0,
        nightsLosingTheirPrice: 0,
        confirmedBookings: 0,
      } satisfies RateChange,
    }),
  )

  await page.goto('/admin/rates')
  await page.getByRole('button', { name: 'New season' }).click()
  await page.getByLabel('Name').fill('Columbus Day weekend')
  await page.getByLabel('First night').fill('2027-06-08')
  await page.getByLabel('Last night').fill('2027-06-10')
  await page.getByLabel('Blue Room').fill('350')
  await page.getByRole('button', { name: 'Save and put on the site' }).click()

  await expect(page.getByText(/^Nothing changes\./)).toBeVisible()
  await expect(page.getByText(/its prices are on the site/)).toHaveCount(0)
  await page.context().close()
})

/**
 * A season saved, or deleted, with the answer lost on the way. The screen says
 * it could not reach the inn, the owner presses Cancel, and the list showed what
 * was there before: the old price, or the season that had gone.
 */
test('the season list is asked for again after a save whose answer was lost', async ({ browser, baseURL }) => {
  const page = await consolePage(browser, baseURL!)
  let board = rateBoard(20000)
  await page.route('**/api/admin/rates', (route) => route.fulfill({ json: board }))
  await page.route('**/api/admin/rates/seasons', async (route) => {
    board = rateBoard(25000)
    await route.abort('connectionreset')
  })
  await page.route('**/api/admin/rates/seasons/41', async (route) => {
    board = { ...board, seasons: [] }
    await route.abort('connectionreset')
  })

  await page.goto('/admin/rates')
  await expect(page.getByText('$200.00')).toBeVisible()
  await page.getByRole('button', { name: 'Edit' }).click()
  await page.getByLabel('Blue Room').fill('250')
  await page.getByRole('button', { name: 'Save and put on the site' }).click()
  await expect(page.getByRole('alert')).toContainText('We could not reach the inn just now')
  await page.getByRole('button', { name: 'Cancel', exact: true }).click()
  await expect(page.getByText('$250.00')).toBeVisible()

  await page.getByRole('button', { name: 'Edit' }).click()
  await page.getByRole('button', { name: 'Delete this season' }).click()
  await page.getByRole('button', { name: 'Delete E2E Season' }).click()
  await expect(page.getByRole('alert')).toContainText('We could not reach the inn just now')
  await page.getByRole('button', { name: 'Cancel', exact: true }).click()
  await expect(page.getByText('E2E Season')).toHaveCount(0)
  await page.context().close()
})
