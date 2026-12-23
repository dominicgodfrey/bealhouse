import { expect, test, type Browser, type Locator, type Page } from '@playwright/test'

import type { AdminCalendar, RateChange } from '../src/lib/console'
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
    extraHTTPHeaders: { 'X-Forwarded-For': `10.98.0.${(visitor % 250) + 1}` },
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

const someNights: RateChange = {
  nights: 30,
  rooms: 1,
  nightsGainingAPrice: 0,
  nightsLosingTheirPrice: 0,
  firstNight: '2027-06-01',
  lastNight: '2027-06-30',
  confirmedBookings: 0,
}

/**
 * The preview is there so that an owner knows what a price will do before it is
 * on the site, and Save closes the editor. A price changed while either was on
 * its way stood under the answer for the old one, or went when the editor did,
 * so the boxes are shut until the answer comes.
 */
test('a season cannot be edited while it is on its way', async ({ browser, baseURL }) => {
  const page = await consolePage(browser, baseURL!)
  const preview = held()
  const save = held()
  await page.route('**/api/admin/rates', (route) => route.fulfill({ json: rateBoard(20000) }))
  await page.route('**/api/admin/rates/preview', async (route) => {
    await preview.released
    await route.fulfill({ json: someNights })
  })
  await page.route('**/api/admin/rates/seasons', async (route) => {
    await save.released
    await route.fulfill({ json: someNights })
  })

  await page.goto('/admin/rates')
  await page.getByRole('button', { name: 'Edit' }).click()
  const price = page.getByLabel('Blue Room')

  await page.getByRole('button', { name: 'What would this change?' }).click()
  await expect(price).toBeDisabled()
  preview.release()
  await expect(page.getByText(/30 nights change/)).toBeVisible()
  await expect(price).toBeEnabled()
  await price.fill('210')
  await expect(page.getByText(/30 nights change/)).toHaveCount(0)

  await page.getByRole('button', { name: 'Save and put on the site' }).click()
  await expect(price).toBeDisabled()
  save.release()
  await expect(page.getByText(/its prices are on the site/)).toBeVisible()
  await page.context().close()
})

/** A form that stays open is not shut, and does not say "Saved" of the edit. */
test('settings changed while they save are not called saved', async ({ browser, baseURL }) => {
  const page = await consolePage(browser, baseURL!)
  const answer = held()
  const sent: { maxStayNights: number }[] = []
  await page.route('**/api/admin/settings', async (route) => {
    if (route.request().method() !== 'PUT') return route.continue()
    sent.push(route.request().postDataJSON())
    await answer.released
    await route.fulfill({ status: 204, body: '' })
  })

  await page.goto('/admin/settings')
  const save = page.getByRole('button', { name: 'Save settings' })
  const saved = page.getByText('Saved. The website uses these from now on.')
  await save.click()
  await expect(page.getByRole('button', { name: 'Saving…' })).toBeVisible()
  await page.getByLabel('Longest stay').fill('29')
  answer.release()
  await expect(save).toBeEnabled()
  await expect(saved).toHaveCount(0)

  await save.click()
  await expect(saved).toBeVisible()
  expect(sent.at(-1)!.maxStayNights).toBe(29)
  await page.context().close()
})

/**
 * Pictures off a phone take a while to go up, and the words beside them are
 * what an owner writes meanwhile. The new picture was added to the page as it
 * stood when the upload began, which put all of that back. Closing the page to
 * look at another one, and coming back to it, makes no difference.
 */
test('what is written while a photograph uploads is kept', async ({ browser, baseURL }) => {
  const page = await consolePage(browser, baseURL!)
  const upload = held()
  await page.route('**/api/admin/copy', (route) =>
    route.fulfill({
      json: [
        {
          slug: 'about',
          heading: '',
          body: 'As it was',
          written: true,
          photos: [{ path: '/logo.svg', alt: 'As it was' }],
        },
      ],
    }),
  )
  await page.route('**/api/admin/photos', async (route) => {
    expect(route.request().headers()['content-type']).toMatch(/^multipart\/form-data; boundary=/)
    await upload.released
    await route.fulfill({ status: 201, json: { path: '/logo.svg?new' } })
  })

  await page.goto('/admin/pages')
  await page.getByRole('button', { name: /^About us/ }).click()
  await page
    .locator('input[type="file"]')
    .setInputFiles({ name: 'porch.jpg', mimeType: 'image/jpeg', buffer: Buffer.from('porch') })
  await expect(page.getByRole('button', { name: 'Uploading 1…' })).toBeVisible()
  const words = page.getByLabel('Words')
  const described = page.getByLabel('Description of the photograph')
  await page.getByRole('button', { name: /^About us/ }).click()
  await expect(words).toHaveCount(0)
  await page.getByRole('button', { name: /^About us/ }).click()
  await words.fill('A new paragraph')
  await described.fill('The porch in June')

  upload.release()
  await expect(described).toHaveCount(2)
  await expect(words).toHaveValue('A new paragraph')
  await expect(described.first()).toHaveValue('The porch in June')
  await page.context().close()
})

/**
 * The same on the events screen, where an event above can be removed while the
 * picture goes up. That moves the one it is for to another place in the list.
 */
test('a photograph stays with its event when another is removed', async ({ browser, baseURL }) => {
  const page = await consolePage(browser, baseURL!)
  const upload = held()
  await page.route('**/api/admin/events', (route) =>
    route.fulfill({
      json: ['Wine dinner', 'Jazz night'].map((title) => ({
        title,
        description: '',
        published: false,
        photos: [],
      })),
    }),
  )
  await page.route('**/api/admin/photos', async (route) => {
    await upload.released
    await route.fulfill({ status: 201, json: { path: '/logo.svg?new' } })
  })

  await page.goto('/admin/events')
  await page
    .locator('input[type="file"]')
    .nth(1)
    .setInputFiles({ name: 'jazz.jpg', mimeType: 'image/jpeg', buffer: Buffer.from('jazz') })
  await expect(page.getByRole('button', { name: 'Uploading 1…' })).toBeVisible()
  await page.getByRole('button', { name: 'Remove this event' }).first().click()
  await page.getByRole('button', { name: 'Yes, remove Wine dinner' }).click()
  const written = page.getByLabel(/^Description(?! of)/)
  await written.fill('Eight in the bar')

  upload.release()
  await expect(page.getByLabel('Description of the photograph')).toHaveCount(1)
  await expect(page.getByLabel('Title')).toHaveCount(1)
  await expect(page.getByLabel('Title')).toHaveValue('Jazz night')
  await expect(written).toHaveValue('Eight in the bar')
  await page.context().close()
})

/**
 * The box a note is written in is emptied when the note has been saved, so what
 * is typed into it on the way would be emptied with it.
 */
test('a note cannot be written over while it saves', async ({ browser, baseURL }) => {
  const page = await consolePage(browser, baseURL!)
  const saving = held()
  const notes: { id: number; body: string; at: string }[] = []
  await page.route('**/api/admin/guests/7', (route) =>
    route.fulfill({
      json: {
        guest: { id: 7, name: 'E2E Guest', email: 'guest@example.test', stays: 0, lifetimeCents: 0, notes: 0 },
        bookings: [],
        notes,
      },
    }),
  )
  await page.route('**/api/admin/guests/7/notes', async (route) => {
    await saving.released
    notes.push({ id: 1, body: route.request().postDataJSON().body, at: '2026-10-05T16:00:00Z' })
    await route.fulfill({ status: 201, json: notes[0] })
  })

  await page.goto('/admin/guests/7')
  const box = page.getByRole('textbox')
  await box.fill('Feather pillows')
  await page.getByRole('button', { name: 'Add a note' }).click()
  await expect(box).toBeDisabled()

  saving.release()
  await expect(page.getByRole('paragraph').filter({ hasText: 'Feather pillows' })).toBeVisible()
  await expect(box).toBeEnabled()
  await expect(box).toHaveValue('')
  await page.context().close()
})

/**
 * The sentence for a lost connection says to try again, and a console on a
 * phone's home screen has no address bar to do it with: every screen that could
 * not load offers it, the gate in front of them included.
 */
test('every console screen that fails to load can be asked again', async ({ browser, baseURL }) => {
  test.setTimeout(60_000)
  const page = await consolePage(browser, baseURL!)
  await page.route('**/api/admin/bookings/BH-E2EAAA', (route) => route.fulfill({ json: detail() }))
  let broken = ''
  let struck = 0
  await page.route('**/api/admin/**', (route) => {
    const path = new URL(route.request().url()).pathname
    if (path !== broken) return route.fallback()
    broken = ''
    struck += 1
    return route.fulfill({ status: 502, contentType: 'text/html', body: '<h1>Bad Gateway</h1>' })
  })

  const heading = (name: string) => page.getByRole('heading', { name, exact: true })
  const button = (name: string) => page.getByRole('button', { name })
  const screens: [string, string, Locator][] = [
    ['today', 'me', heading('Arriving')],
    ['today', 'today', heading('Arriving')],
    ['bookings/BH-E2EAAA', 'bookings/BH-E2EAAA', heading('What it costs')],
    ['calendar', 'calendar', heading('Block a room')],
    ['rates', 'rates', heading('Seasons')],
    ['rooms', 'rooms', button('Edit').first()],
    ['menu', 'menu', button('Publish the menu')],
    ['events', 'events', button('Save events')],
    ['pages', 'attractions', button('Save the list')],
    ['email', 'email-templates', button('Edit').first()],
    ['settings', 'settings', button('Save settings')],
    ['account', 'devices', button('Sign out every phone')],
  ]
  for (const [i, [screen, asks, shown]] of screens.entries()) {
    broken = `/api/admin/${asks}`
    await page.goto(`/admin/${screen}`)
    await expect(page.getByRole('alert')).toContainText('We could not reach the inn just now')
    await expect(shown).toHaveCount(0)
    await page.getByRole('button', { name: 'Try again' }).click()
    await expect(shown).toBeVisible()
    await expect(page.getByRole('alert')).toHaveCount(0)
    expect(struck).toBe(i + 1)
  }
  await page.context().close()
})

/**
 * Blocking a room for a month that is not the one on screen. Nothing on the
 * page changed, so the owner pressed again and was told something already had the
 * room: their own block.
 */
test('a block outside the month on screen can be seen once it is made', async ({ browser, baseURL }) => {
  const page = await consolePage(browser, baseURL!)
  await page.clock.setFixedTime(new Date('2026-12-22T17:00:00Z'))

  const rooms = [
    { id: 7, slug: 'blue-room', name: 'Blue Room' },
    { id: 8, slug: 'rose-chamber', name: 'Rose Chamber' },
  ]
  const blocks: { id: number; roomId: number; startsOn: string; endsOn: string; reason: string }[] = []
  await page.route('**/api/admin/calendar?*', (route) => {
    const asked = new URL(route.request().url()).searchParams
    const from = asked.get('from')!
    const to = asked.get('to')!
    const grid: AdminCalendar = {
      from,
      to,
      rooms: rooms.map((room) => ({
        ...room,
        occupancy: blocks
          .filter((b) => b.roomId === room.id && b.startsOn < to && b.endsOn > from)
          .map((b) => ({ ...b, kind: 'block' as const, source: 'direct' })),
      })),
    }
    return route.fulfill({ json: grid })
  })
  type Asked = { roomId: number; from: string; to: string; reason: string }
  const make = (roomId: number, b: Asked) => {
    blocks.push({ id: blocks.length + 1, roomId, startsOn: b.from, endsOn: b.to, reason: b.reason })
    return blocks.length
  }
  await page.route('**/api/admin/blocks', (route) => {
    const asked = route.request().postDataJSON() as Asked
    return route.fulfill({ status: 201, json: { id: make(asked.roomId, asked) } })
  })
  await page.route('**/api/admin/blocks/all', (route) => {
    const asked = route.request().postDataJSON() as Asked
    return route.fulfill({
      json: {
        blocked: rooms.map((r) => ({ roomId: r.id, name: r.name, id: make(r.id, asked) })),
        skipped: [],
      },
    })
  })

  async function block(room: string, from: string, to: string, why: string) {
    await page.getByRole('combobox').selectOption({ label: room })
    await page.getByLabel('First night blocked').fill(from)
    await page.getByLabel('Back on sale').fill(to)
    await page.getByLabel('Why?').fill(why)
    await page.getByRole('button', { name: 'Take it off sale' }).click()
  }

  await page.goto('/admin/calendar')
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('December 2026')
  await block('Blue Room', '2027-03-08', '2027-03-15', 'Chimney')
  await expect(page.getByText('Chimney', { exact: true })).toBeVisible()

  // Every room at once has a line of its own saying what it did, which has to
  // be there still when the screen has gone to the blocks.
  await block('Every room', '2027-04-05', '2027-04-12', 'Closed')
  await expect(page.getByText('Blocked every room.')).toBeVisible()
  await expect(page.getByText('Closed', { exact: true }).first()).toBeVisible()
  await page.context().close()
})

/**
 * Something taken away, and the answer lost. The block stayed on the screen, and
 * each further press was refused about something that no longer existed.
 */
test('a block put back on sale is gone though the answer was lost', async ({ browser, baseURL }) => {
  const page = await consolePage(browser, baseURL!)
  let gone = false
  await page.route('**/api/admin/calendar?*', (route) => {
    const asked = new URL(route.request().url()).searchParams
    const from = asked.get('from')!
    const to = asked.get('to')!
    const block = { id: 41, roomId: 7, startsOn: from, endsOn: to, kind: 'block' as const, source: 'direct' }
    return route.fulfill({
      json: {
        from,
        to,
        rooms: [
          { id: 7, slug: 'blue-room', name: 'Blue Room', occupancy: gone ? [] : [{ ...block, reason: 'The boiler' }] },
        ],
      } satisfies AdminCalendar,
    })
  })
  await page.route('**/api/admin/blocks/41', (route) => {
    gone = true
    return route.abort('connectionreset')
  })

  await page.goto('/admin/calendar')
  await page.getByRole('button', { name: 'Put it back on sale' }).click()
  await expect(page.getByRole('alert')).toContainText('We could not reach the inn just now')
  await expect(page.getByText('The boiler')).toHaveCount(0)
  await expect(page.getByRole('button', { name: 'Put it back on sale' })).toHaveCount(0)
  await page.context().close()
})

/**
 * Each search is two requests, and the console is allowed so many a minute. An
 * email address typed straight through asked at every letter, and near its end
 * the results gave way to "too many requests".
 */
test('the search asks when the typing stops, not at every letter', async ({ browser, baseURL }) => {
  const page = await consolePage(browser, baseURL!)
  const asked: string[] = []
  await page.route('**/api/admin/guests?*', (route) => {
    asked.push(new URL(route.request().url()).searchParams.get('q')!)
    return route.fulfill({ json: [] })
  })
  await page.goto('/admin/bookings')
  const box = page.getByLabel('Find a booking or a guest')
  await box.pressSequentially('bartholomew@example.test', { delay: 40 })
  await expect(page.getByText('Nothing matches that: no bookings and nobody.')).toBeVisible()
  expect(asked.at(-1)).toBe('bartholomew@example.test')
  // One, but for a slow machine's own pauses.
  expect(asked.length).toBeLessThan(6)
  await expect(page).toHaveURL(/q=bartholomew%40example\.test/)

  // And what the address says is what the box says.
  await page.goto('/admin/bookings?q=Sarah')
  await expect(box).toHaveValue('Sarah')
  await page.context().close()
})

/**
 * A console left on the Today screen overnight. In the morning it said "Today"
 * over yesterday's arrivals, and the button that would have moved it on was
 * greyed out because it believed it was there already.
 */
test('the Today board is today’s when the owner comes back to it', async ({ browser, baseURL }) => {
  const page = await consolePage(browser, baseURL!)
  const asked: (string | null)[] = []
  await page.route('**/api/admin/today*', (route) => {
    const on = new URL(route.request().url()).searchParams.get('on')
    asked.push(on)
    return route.fulfill({
      json: {
        date: on,
        arrivals: [],
        departures: [],
        inHouse: [],
        checkinTime: '3:00 PM',
        checkoutTime: '11:00 AM',
        flagged: 0,
        newInquiries: 0,
      },
    })
  })

  // Seven in the evening at the inn.
  await page.clock.install({ time: new Date('2026-10-05T23:00:00Z') })
  await page.goto('/admin/today')
  await expect(page.getByRole('heading', { name: 'Arriving' })).toBeVisible()
  expect(asked.at(-1)).toBe('2026-10-05')

  // Seven the next morning, and the phone is picked up: what a browser tells a
  // page it had put aside.
  await page.clock.fastForward('12:00:00')
  await page.evaluate(() => {
    window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true }))
    document.dispatchEvent(new Event('visibilitychange'))
    window.dispatchEvent(new Event('focus'))
  })

  await expect.poll(() => asked.at(-1)).toBe('2026-10-06')
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('Today')
  await expect(page.getByText(/Oct 6/)).toBeVisible()
  await page.context().close()
})

/**
 * A session that ends with a booking half taken. The gate closes and asks for
 * the passkey, as it should, and the form behind it was rebuilt empty: the guest
 * was still on the line, and their name, their number and their dates had to be
 * asked for again.
 *
 * The passkey itself is answered here, since a headless browser has none.
 */
test('signing in again gives back the form that was being filled in', async ({ browser, baseURL }) => {
  const page = await consolePage(browser, baseURL!)
  await page.addInitScript(() => {
    Object.defineProperty(window, 'PublicKeyCredential', {
      configurable: true,
      value: {
        parseCreationOptionsFromJSON: () => ({}),
        parseRequestOptionsFromJSON: () => ({}),
      },
    })
    Object.defineProperty(navigator, 'credentials', {
      configurable: true,
      value: { create: async () => null, get: async () => ({ toJSON: () => ({}) }) },
    })
  })
  await page.route('**/api/admin/auth/login/begin', (route) => route.fulfill({ json: { publicKey: {} } }))
  await page.route('**/api/admin/auth/login/finish', async (route) => {
    // The session a real sign-in would have made.
    await owner.signIn(page.context(), baseURL!)
    await route.fulfill({ json: { name: 'The Beal House' } })
  })

  await page.goto('/admin/bookings/new')
  const room = page.getByRole('combobox')
  await expect.poll(() => room.locator('option').count()).toBeGreaterThan(1)
  await room.selectOption({ index: 1 })
  await page.getByLabel('Name', { exact: true }).fill('E2E Caller')
  await page.getByRole('textbox', { name: /^Email/ }).fill('caller@example.test')
  await page.getByRole('textbox', { name: /^Phone/ }).fill('603 555 0109')

  // The session ends on the server; "Book it" is what finds out. Refused at the
  // gate, so nothing is booked.
  await page.context().clearCookies()
  await page.getByRole('button', { name: 'Book it' }).click()
  await expect(page.getByRole('heading', { name: 'The Beal House console' })).toBeVisible()
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()

  await expect(page.getByRole('heading', { name: 'Take a booking' })).toBeVisible()
  await expect(page.getByLabel('Name', { exact: true })).toHaveValue('E2E Caller')
  await expect(page.getByRole('textbox', { name: /^Phone/ })).toHaveValue('603 555 0109')
  await expect(page.getByRole('button', { name: 'Book it' })).toBeEnabled()

  // Signing out on purpose lets it all go. Answered here, since the session is
  // the one every test in this file uses.
  await page.route('**/api/admin/auth/logout', async (route) => {
    await page.context().clearCookies()
    await route.fulfill({ status: 204, body: '' })
  })
  await page.getByRole('button', { name: 'Sign out', exact: true }).click()
  await expect(page.getByRole('heading', { name: 'The Beal House console' })).toBeVisible()
  await expect(page.locator('input')).toHaveCount(0)
  await page.context().close()
})

/**
 * Putting the original wording back threw the owner's away on the server and
 * not in the editor, which opened on it again: one more Save and guests were
 * being sent it after all.
 */
test('an email put back to the original opens on the original', async ({ browser, baseURL }) => {
  const page = await consolePage(browser, baseURL!)
  const shipped = { name: 'checkout_reminder', subject: 'Safe travels', body: 'As shipped', edited: false, fields: [] }
  let kept = { ...shipped, subject: 'Mind the step', body: 'As I wrote it', edited: true }
  await page.route('**/api/admin/email-templates', (route) => route.fulfill({ json: [kept] }))
  await page.route('**/api/admin/email-templates/checkout_reminder', (route) => {
    kept = shipped
    return route.fulfill({ status: 204, body: '' })
  })

  await page.goto('/admin/email')
  await page.getByRole('button', { name: 'Edit' }).click()
  await expect(page.getByLabel('Body')).toHaveValue('As I wrote it')
  await page.getByRole('button', { name: 'Put the original back' }).click()
  await page.getByRole('button', { name: 'Yes, put the original back' }).click()
  await expect(page.getByText('Safe travels')).toBeVisible()
  await page.getByRole('button', { name: 'Edit' }).click()
  await expect(page.getByLabel('Body')).toHaveValue('As shipped')
  await expect(page.getByLabel('Subject')).toHaveValue('Safe travels')
  await page.context().close()
})

/**
 * While Stripe's script was on its way, taking a card was an empty box over a
 * dead button, and nothing to say why with the guest on the line.
 */
test('taking a card says that the card form is on its way', async ({ browser, baseURL }) => {
  const page = await consolePage(browser, baseURL!)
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
  const script = held()
  await page.route('https://js.stripe.com/**', async (route) => {
    await script.released
    await route.abort()
  })
  await page.goto('/admin/bookings/BH-E2EAAA/collect')
  await expect(page.getByText('Loading the card form')).toBeVisible()
  await expect(page.getByRole('button', { name: 'Charge this card' })).toBeDisabled()
  script.release()
  await expect(page.getByRole('alert')).toContainText('The card form did not load, so nothing has been charged.')
  await expect(page.getByRole('button', { name: 'Try again' })).toBeVisible()
  await page.context().close()
})
